import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { WizardStep } from '@patternfly/react-core';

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
  const [currentStep, setCurrentStep] = useState<string>('details');
  const [signingSecret, setSigningSecret] = useState<string>();
  const [submitError, setSubmitError] = useState<Error>();

  const {
    mutateAsync: createSubscription,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(NotificationSubscriptions);

  const validationSchema = useMemo(() => getSubscriptionWizardSchema(t), [t]);

  if (signingSecret) {
    return <SigningSecretDialog secret={signingSecret} onDone={() => navigate('/notifications')} />;
  }

  const onSubmit = async (values: SubscriptionWizardValues) => {
    let filter: string;
    try {
      filter = composeSubscriptionFilter(values);
    } catch {
      setSubmitError(
        new Error(t('The rule could not be created from these values. Review the Match step.')),
      );
      return;
    }
    try {
      const created = await createSubscription({
        object: {
          metadata: { name: values.name },
          spec: {
            channel: {
              type: NotificationSubscriptionChannelType.WEBHOOK,
              target: values.target,
            },
            filter,
            paused: false,
          },
        },
      });
      if (!created.signingSecret) {
        setSubmitError(new Error(t('The server did not return a signing secret for this rule.')));
        return;
      }
      setSigningSecret(created.signingSecret);
    } catch {
      // Surfaced via createError in the footer.
    }
  };

  return (
    <ResourceWizardShell<SubscriptionWizardValues, string>
      initialValues={INITIAL_VALUES}
      validationSchema={validationSchema}
      onSubmit={onSubmit}
      parentTo="/notifications"
      parentLabel={t('Notifications')}
      title={t('Create notification rule')}
      navAriaLabel={t('Notification rule steps')}
      onStepChange={setCurrentStep}
      footer={
        <OSACWizardFooter
          onCancel={() => navigate('/notifications')}
          stepHasErrors={subscriptionStepHasErrors}
          submitLabel={t('Create notification rule')}
          errorTitle={t('Unable to create the notification rule')}
          error={createError ?? submitError}
          onErrorReset={() => {
            resetCreateError();
            setSubmitError(undefined);
          }}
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
    </ResourceWizardShell>
  );
};

export default NotificationSubscriptionWizard;
