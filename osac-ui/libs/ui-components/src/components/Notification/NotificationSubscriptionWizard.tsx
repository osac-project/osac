import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Alert,
  Card,
  CardBody,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  ExpandableSection,
  Flex,
  FormGroup,
  Label,
  PageSection,
  PageSectionTypes,
  Stack,
  StackItem,
  Wizard,
  WizardStep,
} from '@patternfly/react-core';
import BoltIcon from '@patternfly/react-icons/dist/esm/icons/bolt-icon';
import { Formik, useFormikContext } from 'formik';
import type { FormikErrors } from 'formik';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import {
  NotificationSeverity,
  NotificationSubscriptionChannelType,
  NotificationSubscriptions,
} from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import { severityInFilter } from '@osac/ui-components/api/v1/notifications';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import { CheckboxField } from '@osac/ui-components/components/Form/CheckboxField';
import {
  FieldValidationProvider,
  useFieldValidation,
} from '@osac/ui-components/components/Form/FieldValidationContext';
import LeaveFormConfirmation from '@osac/ui-components/components/Form/LeaveFormConfirmation';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import SigningSecretDialog from './SigningSecretDialog';
import { isValidWebhookUrl } from './webhookUrl';

interface SubscriptionWizardValues {
  name: string;
  target: string;
  severityInfo: boolean;
  severityWarning: boolean;
  severityCritical: boolean;
  advancedFilter: string;
}

/** Server-side cap on the subscription filter (see private_notification_subscriptions_server.go). */
const MAX_FILTER_LENGTH = 2048;

const INITIAL_VALUES: SubscriptionWizardValues = {
  name: '',
  target: '',
  severityInfo: false,
  severityWarning: false,
  severityCritical: false,
  advancedFilter: '',
};

const selectedSeverities = (values: SubscriptionWizardValues): NotificationSeverity[] => {
  const severities: NotificationSeverity[] = [];
  if (values.severityInfo) {
    severities.push(NotificationSeverity.INFO);
  }
  if (values.severityWarning) {
    severities.push(NotificationSeverity.WARNING);
  }
  if (values.severityCritical) {
    severities.push(NotificationSeverity.CRITICAL);
  }
  return severities;
};

/**
 * Composes the filter the server stores on the subscription. The Match step
 * requires at least one severity or an advanced filter, so reaching neither is
 * a bug in the wizard, not a state to paper over.
 */
const composeSubscriptionFilter = (values: SubscriptionWizardValues): string => {
  const advanced = values.advancedFilter.trim();
  if (advanced) {
    return advanced;
  }
  const selected = selectedSeverities(values);
  if (selected.length === 0) {
    throw new Error('composeSubscriptionFilter called with no severities and no advanced filter');
  }
  return severityInFilter(selected);
};

const matchSummary = (values: SubscriptionWizardValues, t: TFunction): string => {
  const advanced = values.advancedFilter.trim();
  if (advanced) {
    return advanced;
  }
  const selected = selectedSeverities(values);
  if (selected.length === 0) {
    return t('All severities');
  }
  const labels: Record<NotificationSeverity, string> = {
    [NotificationSeverity.UNSPECIFIED]: '',
    [NotificationSeverity.INFO]: t('Info'),
    [NotificationSeverity.WARNING]: t('Warning'),
    [NotificationSeverity.CRITICAL]: t('Critical'),
  };
  return selected.map((severity) => labels[severity]).join(', ');
};

const getSubscriptionWizardSchema = (t: TFunction) =>
  Yup.object({
    name: resourceNameSchema(t),
    target: Yup.string()
      .required(t('Webhook URL is required'))
      .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
    severityInfo: Yup.boolean().required(),
    severityWarning: Yup.boolean().required(),
    severityCritical: Yup.boolean().required(),
    advancedFilter: Yup.string()
      .default('')
      .max(MAX_FILTER_LENGTH, ({ max }) =>
        t('Filter must be at most {{max}} characters.', { max }),
      ),
  }).test(
    'match-requirement',
    t('Select at least one severity or provide an advanced filter.'),
    function (values) {
      const anySeverity =
        values?.severityInfo || values?.severityWarning || values?.severityCritical;
      const advanced = values?.advancedFilter?.trim();
      if (anySeverity || advanced) {
        return true;
      }
      return this.createError({
        path: 'match',
        message: t('Select at least one severity or provide an advanced filter.'),
      });
    },
  );

const subscriptionStepHasErrors = (
  stepId: string,
  errors: FormikErrors<SubscriptionWizardValues> & { match?: string },
): boolean => {
  switch (stepId) {
    case 'details':
      return Boolean(errors.name || errors.target);
    case 'match':
      return Boolean(errors.match);
    default:
      return false;
  }
};

const MatchRequirementError = () => {
  const { errors } = useFormikContext<SubscriptionWizardValues & { match?: string }>();
  const { showErrors } = useFieldValidation();
  const message = errors.match;
  if (!showErrors || !message) {
    return null;
  }
  return <Alert variant="danger" isInline title={message} />;
};

const DetailsStep = () => {
  const { t } = useTranslation();

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">{t('Enter a name and a webhook destination for the rule.')}</Content>
      </StackItem>
      <StackItem>
        <FormGroup label={t('Channel')} fieldId="subscription-channel-webhook" isRequired>
          <Card id="subscription-channel-webhook" isCompact isSelected isDisabled>
            <CardBody>
              <Flex direction={{ default: 'column' }} gap={{ default: 'gapSm' }}>
                <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                  <BoltIcon aria-hidden />
                  <strong>{t('Webhook')}</strong>
                  <Label color="grey" isCompact>
                    {t('Selected')}
                  </Label>
                </Flex>
                <Content component="small">{t('POST JSON to your endpoint.')}</Content>
              </Flex>
            </CardBody>
          </Card>
        </FormGroup>
      </StackItem>
      <StackItem>
        <OsacForm>
          <TextField
            name="name"
            label={t('Name')}
            fieldId="subscription-name"
            isRequired
            helperText={t('Name must be a valid DNS label (RFC 1035).')}
          />
          <TextField
            name="target"
            label={t('Webhook URL')}
            fieldId="subscription-target"
            isRequired
            helperText={t('An https endpoint that receives the webhook POST.')}
          />
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

const MatchStep = () => {
  const { t } = useTranslation();
  const [isAdvancedOpen, setIsAdvancedOpen] = useState(false);

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">{t('Choose what you want to hear about.')}</Content>
      </StackItem>
      <StackItem>
        <FormGroup label={t('Severity')} fieldId="subscription-severities" role="group">
          <Stack hasGutter>
            <CheckboxField
              name="severityInfo"
              label={t('Info')}
              fieldId="subscription-severity-info"
            />
            <CheckboxField
              name="severityWarning"
              label={t('Warning')}
              fieldId="subscription-severity-warning"
            />
            <CheckboxField
              name="severityCritical"
              label={t('Critical')}
              fieldId="subscription-severity-critical"
            />
          </Stack>
        </FormGroup>
      </StackItem>
      <StackItem>
        <MatchRequirementError />
      </StackItem>
      <StackItem>
        <ExpandableSection
          isExpanded={isAdvancedOpen}
          onToggle={(_event, expanded) => setIsAdvancedOpen(expanded)}
          toggleText={t('Advanced filter (CEL) — overrides the severity selection')}
          toggleWrapper="h3"
        >
          <TextAreaField
            name="advancedFilter"
            label={t('Filter (CEL)')}
            fieldId="subscription-advanced-filter"
            rows={4}
            helperText={t(
              'CEL expression over a notification, for example this.spec.severity in [2, 3].',
            )}
          />
        </ExpandableSection>
      </StackItem>
    </Stack>
  );
};

const ReviewStep = () => {
  const { t } = useTranslation();
  const { values } = useFormikContext<SubscriptionWizardValues>();

  return (
    <DescriptionList isCompact aria-label={t('Review')}>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
        <DescriptionListDescription>{values.name}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Channel')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Webhook')}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Webhook URL')}</DescriptionListTerm>
        <DescriptionListDescription>{values.target}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Match')}</DescriptionListTerm>
        <DescriptionListDescription>{matchSummary(values, t)}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Scope')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Entire tenant')}</DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

const NotificationSubscriptionWizard = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [currentStep, setCurrentStep] = useState<string>('details');
  const [signingSecret, setSigningSecret] = useState<string>();
  const [submitError, setSubmitError] = useState<string>();

  const {
    mutateAsync: createSubscription,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(NotificationSubscriptions);

  const validationSchema = useMemo(() => getSubscriptionWizardSchema(t), [t]);

  if (signingSecret) {
    return <SigningSecretDialog secret={signingSecret} onDone={() => navigate('/notifications')} />;
  }

  return (
    <Formik<SubscriptionWizardValues>
      initialValues={INITIAL_VALUES}
      validationSchema={validationSchema}
      onSubmit={async (values) => {
        try {
          const created = await createSubscription({
            object: {
              metadata: { name: values.name.trim() },
              spec: {
                channel: {
                  type: NotificationSubscriptionChannelType.WEBHOOK,
                  target: values.target.trim(),
                },
                filter: composeSubscriptionFilter(values),
                paused: false,
              },
            },
          });
          if (!created.signingSecret) {
            setSubmitError(t('The server did not return a signing secret for this rule.'));
            return;
          }
          setSigningSecret(created.signingSecret);
        } catch (mutationError) {
          // The footer alert shows the mutation error. A throw here means the
          // request never reached the server; say so explicitly.
          setSubmitError(
            mutationError instanceof Error
              ? mutationError.message
              : t('The subscription could not be created.'),
          );
        }
      }}
    >
      <FieldValidationProvider>
        <LeaveFormConfirmation />
        {submitError ? (
          <PageSection hasBodyWrapper={false}>
            <Alert variant="danger" isInline title={submitError} role="alert" />
          </PageSection>
        ) : null}
        <PageSection
          hasBodyWrapper={false}
          type={PageSectionTypes.wizard}
          aria-label={t('Create notification rule')}
        >
          <Wizard
            navAriaLabel={t('Notification rule steps')}
            isVisitRequired
            onStepChange={(_, step) => setCurrentStep(String(step.id))}
            footer={
              <OSACWizardFooter
                onCancel={() => navigate(-1)}
                stepHasErrors={subscriptionStepHasErrors}
                submitLabel={t('Create notification rule')}
                errorTitle={t('Unable to create the notification rule')}
                error={createError}
                onErrorReset={resetCreateError}
              />
            }
          >
            <WizardStep id="details" name={t('Details')}>
              {currentStep === 'details' && <DetailsStep />}
            </WizardStep>
            <WizardStep id="match" name={t('Match')}>
              {currentStep === 'match' && <MatchStep />}
            </WizardStep>
            <WizardStep id="review" name={t('Review')}>
              {currentStep === 'review' && <ReviewStep />}
            </WizardStep>
          </Wizard>
        </PageSection>
      </FieldValidationProvider>
    </Formik>
  );
};

export default NotificationSubscriptionWizard;
