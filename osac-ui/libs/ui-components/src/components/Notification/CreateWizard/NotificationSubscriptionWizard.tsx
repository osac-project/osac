import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  Content,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  WizardStep,
} from '@patternfly/react-core';
import CheckCircleIcon from '@patternfly/react-icons/dist/esm/icons/check-circle-icon';

import { NotificationSubscriptionChannelType, NotificationSubscriptions } from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import ResourceWizardShell from '@osac/ui-components/components/Resource/ResourceWizardShell';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SigningSecretDialog from '../SigningSecretDialog';
import DetailsStep from './DetailsStep';
import MatchStep from './MatchStep';
import ReviewStep from './ReviewStep';
import { getSubscriptionWizardSchema, subscriptionStepHasErrors } from './schema';
import { INITIAL_VALUES, type SubscriptionWizardValues } from './types';
import { composeSubscriptionFilter } from './utils';

const NotificationSubscriptionWizard = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [currentStep, setCurrentStep] = useState<string>('general');
  const [signingSecret, setSigningSecret] = useState<string>();

  const {
    mutateAsync: createSubscription,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(NotificationSubscriptions);

  const validationSchema = useMemo(() => getSubscriptionWizardSchema(t), [t]);

  const onSubmit = async (values: SubscriptionWizardValues) => {
    try {
      const created = await createSubscription({
        object: {
          metadata: { name: values.name },
          spec: {
            channel: {
              type: NotificationSubscriptionChannelType.WEBHOOK,
              target: values.target,
            },
            filter: composeSubscriptionFilter(values),
            paused: false,
          },
        },
      });
      // The create response carries signing_secret by contract; the results
      // screen shows it once and then it is gone.
      setSigningSecret(created.signingSecret);
    } catch {
      // useCreateResource exposes the failure through createError, which the
      // wizard footer announces; Formik must not reject on top of that.
    }
  };

  if (signingSecret) {
    return (
      <>
        <EmptyState
          icon={CheckCircleIcon}
          titleText={t('Notification preferences saved')}
          headingLevel="h1"
        >
          <EmptyStateBody>
            <Content component="p">
              {t(
                'The preference forwards matching notifications to your webhook. You can pause or delete it from the Preferences tab.',
              )}
            </Content>
          </EmptyStateBody>
          <EmptyStateFooter>
            <EmptyStateActions>
              <Button variant="primary" onClick={() => navigate('/notifications?tab=rules')}>
                {t('View notification preferences')}
              </Button>
            </EmptyStateActions>
          </EmptyStateFooter>
        </EmptyState>
        <SigningSecretDialog
          secret={signingSecret}
          onDone={() => navigate('/notifications?tab=rules')}
        />
      </>
    );
  }

  return (
    <ResourceWizardShell<SubscriptionWizardValues, string>
      initialValues={INITIAL_VALUES}
      validationSchema={validationSchema}
      onSubmit={onSubmit}
      parentTo="/notifications"
      parentLabel={t('Notifications')}
      title={t('Notification preferences')}
      navAriaLabel={t('Notification preference steps')}
      blockWhileSubmitting
      onStepChange={setCurrentStep}
      footer={
        <OSACWizardFooter
          onCancel={() => navigate('/notifications')}
          stepHasErrors={subscriptionStepHasErrors}
          submitLabel={t('Save')}
          errorTitle={t('Unable to save the notification preference')}
          error={createError}
          suppressValidationAlert
          onErrorReset={resetCreateError}
        />
      }
    >
      <WizardStep id="general" name={t('General')}>
        {currentStep === 'general' && <DetailsStep />}
      </WizardStep>
      <WizardStep id="match" name={t('Applies to')}>
        {currentStep === 'match' && <MatchStep />}
      </WizardStep>
      <WizardStep id="review" name={t('Review')}>
        {currentStep === 'review' && <ReviewStep />}
      </WizardStep>
    </ResourceWizardShell>
  );
};

export default NotificationSubscriptionWizard;
