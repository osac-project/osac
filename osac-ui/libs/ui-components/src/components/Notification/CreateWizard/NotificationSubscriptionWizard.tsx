import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Alert, Button, Content, Flex, FlexItem, WizardStep } from '@patternfly/react-core';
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
  const [secretError, setSecretError] = useState<string>();
  const [isCreated, setIsCreated] = useState(false);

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
      if (!created.signingSecret) {
        // A successful create without a secret cannot be signed into; say so on the
        // results screen instead of leaving the user with an unhandled rejection.
        setSecretError(t('The server did not return a signing secret for this rule.'));
        setIsCreated(true);
        return;
      }
      setSigningSecret(created.signingSecret);
      setIsCreated(true);
    } catch {
      // useCreateResource exposes the failure through createError, which the
      // wizard footer announces; Formik must not reject on top of that.
    }
  };

  if (isCreated) {
    return (
      <>
        <Flex
          direction={{ default: 'column' }}
          alignItems={{ default: 'alignItemsCenter' }}
          spaceItems={{ default: 'spaceItemsMd' }}
          style={{ maxWidth: '34rem', margin: '4rem auto', textAlign: 'center' }}
        >
          <FlexItem>
            <CheckCircleIcon size={48} aria-hidden />
          </FlexItem>
          <FlexItem>
            <Content component="h1">{t('Notification rule created')}</Content>
          </FlexItem>
          {secretError ? (
            <FlexItem style={{ width: '100%' }}>
              <Alert variant="danger" isInline title={secretError} />
            </FlexItem>
          ) : null}
          <FlexItem>
            <Content component="p">
              {t(
                'The rule forwards matching notifications to your webhook. You can pause or delete it from the Rules tab.',
              )}
            </Content>
          </FlexItem>
          <FlexItem>
            <Button variant="primary" onClick={() => navigate('/notifications?tab=rules')}>
              {t('View notification rules')}
            </Button>
          </FlexItem>
        </Flex>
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
