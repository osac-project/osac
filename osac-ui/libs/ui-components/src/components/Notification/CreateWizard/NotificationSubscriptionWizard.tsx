import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  Content,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  PageSection,
  Spinner,
  WizardStep,
} from '@patternfly/react-core';
import CheckCircleIcon from '@patternfly/react-icons/dist/esm/icons/check-circle-icon';

import { NotificationSubscriptionChannelType, NotificationSubscriptions } from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import { composeSubscriptionFilter } from '@osac/ui-components/components/Notification/notifications';
import ResourceWizardShell from '@osac/ui-components/components/Resource/ResourceWizardShell';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SigningSecretDialog from '../SigningSecretDialog';
import DetailsStep from './DetailsStep';
import MatchStep from './MatchStep';
import ReviewStep from './ReviewStep';
import { getSubscriptionWizardSchema, subscriptionStepHasErrors } from './schema';
import { INITIAL_VALUES, type SubscriptionWizardValues } from './types';
import { subscriptionMatchFromValues } from './utils';

const NotificationSubscriptionWizard = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [currentStep, setCurrentStep] = useState<string>('general');
  const [signingSecret, setSigningSecret] = useState<string>();

  // The wizard's gate is the same SSAR check its CreateButton wires, so a
  // user the button allows can never bounce off the route: the check renders
  // its own states instead of unmounting the route while it resolves.
  const { allowed: canCreate, isLoading: permissionLoading } = usePermissions(
    NotificationSubscriptions,
    'create',
  );

  const {
    mutateAsync: createSubscription,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(NotificationSubscriptions);

  const validationSchema = useMemo(() => getSubscriptionWizardSchema(t), [t]);

  const onSubmit = async (values: SubscriptionWizardValues) => {
    // The schema guarantees the mode's own fields; the narrowing throws on a
    // wizard bug instead of submitting a half-built filter.
    const match = subscriptionMatchFromValues(values);
    try {
      const created = await createSubscription({
        object: {
          metadata: { name: values.name },
          spec: {
            channel: {
              type: NotificationSubscriptionChannelType.WEBHOOK,
              target: values.target,
            },
            filter: composeSubscriptionFilter(match),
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

  if (permissionLoading) {
    return (
      <PageSection hasBodyWrapper={false}>
        <Spinner aria-label={t('Loading')} />
      </PageSection>
    );
  }

  if (!canCreate) {
    return (
      <PageSection hasBodyWrapper={false}>
        <UnauthorizedErrorState headingLevel="h1" />
      </PageSection>
    );
  }

  if (signingSecret) {
    return (
      <>
        <EmptyState
          icon={CheckCircleIcon}
          titleText={t('Notification subscriptions saved')}
          headingLevel="h1"
        >
          <EmptyStateBody>
            <Content component="p">
              {t(
                'The subscription forwards matching notifications to your webhook. You can pause or delete it from the Subscriptions tab.',
              )}
            </Content>
          </EmptyStateBody>
          <EmptyStateFooter>
            <EmptyStateActions>
              <Button
                variant="primary"
                onClick={() => navigate('/notifications?tab=subscriptions')}
              >
                {t('View notification subscriptions')}
              </Button>
            </EmptyStateActions>
          </EmptyStateFooter>
        </EmptyState>
        <SigningSecretDialog
          secret={signingSecret}
          onDone={() => navigate('/notifications?tab=subscriptions')}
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
      title={t('Notification subscriptions')}
      navAriaLabel={t('Notification subscription steps')}
      onStepChange={setCurrentStep}
      footer={
        <OSACWizardFooter
          onCancel={() => navigate('/notifications')}
          stepHasErrors={subscriptionStepHasErrors}
          submitLabel={t('Save')}
          errorTitle={t('Unable to save the notification subscription')}
          error={createError}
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
