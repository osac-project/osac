import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button, Content, Stack, StackItem, WizardStep } from '@patternfly/react-core';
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
  const [isCreated, setIsCreated] = useState(false);

  const {
    mutateAsync: createSubscription,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(NotificationSubscriptions);

  const validationSchema = useMemo(() => getSubscriptionWizardSchema(t), [t]);

  const onSubmit = async (values: SubscriptionWizardValues) => {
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
    if (!created.signingSecret) {
      // A successful create without a secret cannot be signed into; fail loudly.
      throw new Error(t('The server did not return a signing secret for this rule.'));
    }
    setSigningSecret(created.signingSecret);
    setIsCreated(true);
  };

  if (isCreated) {
    return (
      <>
        <Stack
          hasGutter
          alignItems={{ default: 'alignItemsCenter' }}
          style={{ maxWidth: '34rem', margin: '4rem auto', textAlign: 'center' }}
        >
          <StackItem>
            <CheckCircleIcon
              size="3xl"
              color="var(--pf-t--global--color--status--success--default)"
              aria-hidden
            />
          </StackItem>
          <StackItem>
            <Content component="h1">{t('Notification rule created')}</Content>
          </StackItem>
          <StackItem>
            <Content component="p">
              {t(
                'The rule forwards matching notifications to your webhook. You can pause or delete it from the Rules tab.',
              )}
            </Content>
          </StackItem>
          <StackItem>
            <Button variant="primary" onClick={() => navigate('/notifications?tab=rules')}>
              {t('View notification rules')}
            </Button>
          </StackItem>
        </Stack>
        {signingSecret ? (
          <SigningSecretDialog
            secret={signingSecret}
            onDone={() => navigate('/notifications?tab=rules')}
          />
        ) : null}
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
      title={t('Create notification rule')}
      navAriaLabel={t('Notification rule steps')}
      onStepChange={setCurrentStep}
      footer={
        <OSACWizardFooter
          onCancel={() => navigate('/notifications')}
          stepHasErrors={subscriptionStepHasErrors}
          submitLabel={t('Create notification rule')}
          errorTitle={t('Unable to create the notification rule')}
          error={createError}
          suppressValidationAlert
          onErrorReset={resetCreateError}
        />
      }
    >
      <WizardStep id="general" name={t('General')}>
        {currentStep === 'general' && <DetailsStep />}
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
