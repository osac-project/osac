import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import {
  ProgressStep,
  ProgressStepVariant,
  ProgressStepper,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { RhUiInProgressIcon } from '@patternfly/react-icons/dist/esm/icons/rh-ui-in-progress-icon';

import { TenantState } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import { Timestamp } from '../../Primitives/Timestamp';
import { tenantBillingStepPath } from '../routes';
import { tenantBillingStateLabel } from '../tenantBilling';
import type { getTenantSetupSteps } from '../tenantSetupSteps';
import { tenantSyncStateLabelText } from '../TenantStatusLabel';
import type { TenantBilling } from '../useTenantBilling';

interface TenantSetupProps {
  tenantId: string;
  steps: ReturnType<typeof getTenantSetupSteps>;
  billing: TenantBilling;
}

const TenantSetup = ({ tenantId, steps, billing }: TenantSetupProps) => {
  const { t } = useTranslation();

  return (
    <section aria-labelledby="tenant-setup-title">
      <Stack hasGutter>
        <StackItem>
          <Title headingLevel="h2" id="tenant-setup-title">
            {t('Tenant setup')}
          </Title>
        </StackItem>
        <StackItem>
          <ProgressStepper isVertical aria-label={t('Tenant setup steps')}>
            {steps.map((step) => {
              let title: string;
              let description: ReactNode;
              let marker: ProgressStepVariant;
              let statusText: string;

              if (step.type === 'tenant-created') {
                title = t('Tenant created');
                description = <Timestamp value={step.timestamp} />;
                marker = ProgressStepVariant.success;
                statusText = t('Complete');
              } else if (step.type === 'billing-account') {
                title = t('Billing account');
                switch (step.state.kind) {
                  case 'connected':
                    description = step.state.accountName;
                    marker = ProgressStepVariant.success;
                    statusText = t('Complete');
                    break;
                  case 'failed':
                    description = t('Billing not linked yet');
                    marker = ProgressStepVariant.danger;
                    statusText = t('Failed');
                    break;
                  case 'pending':
                    description = tenantBillingStateLabel(step.state, billing.providerName, t);
                    marker = ProgressStepVariant.pending;
                    statusText = t('In progress');
                    break;
                  case 'loading':
                    description = t('Checking billing status…');
                    marker = ProgressStepVariant.pending;
                    statusText = t('In progress');
                    break;
                  case 'error':
                    description = t('Billing status unavailable');
                    marker = ProgressStepVariant.pending;
                    statusText = t('In progress');
                    break;
                  case 'account-inactive':
                  case 'account-details-unavailable':
                    description = step.state.accountName || t('Billing not linked yet');
                    marker = ProgressStepVariant.pending;
                    statusText = t('In progress');
                    break;
                  case 'not-linked':
                    description = t('Billing not linked yet');
                    marker = ProgressStepVariant.pending;
                    statusText = t('In progress');
                    break;
                }
              } else {
                title = t('Identity provider');
                const syncState = step.state;
                description = [tenantSyncStateLabelText(syncState, t), step.tenantName]
                  .filter(Boolean)
                  .join(' · ');
                marker =
                  syncState === TenantState.FAILED
                    ? ProgressStepVariant.danger
                    : syncState === TenantState.SYNCED
                      ? ProgressStepVariant.success
                      : ProgressStepVariant.pending;
                statusText =
                  syncState === TenantState.FAILED
                    ? t('Failed')
                    : syncState === TenantState.SYNCED
                      ? t('Complete')
                      : t('In progress');
              }

              const descriptionText = typeof description === 'string' ? description : undefined;

              return (
                <ProgressStep
                  key={step.type}
                  id={`tenant-setup-${step.type}`}
                  titleId={`tenant-setup-${step.type}-title`}
                  variant={marker}
                  aria-label={[title, statusText, descriptionText].filter(Boolean).join(', ')}
                  description={description}
                  icon={marker === ProgressStepVariant.pending ? <RhUiInProgressIcon /> : undefined}
                >
                  {step.type === 'billing-account' ? (
                    <Link to={tenantBillingStepPath(tenantId)}>{title}</Link>
                  ) : (
                    title
                  )}
                  <span className="pf-v6-screen-reader">{statusText}</span>
                </ProgressStep>
              );
            })}
          </ProgressStepper>
        </StackItem>
      </Stack>
    </section>
  );
};

export default TenantSetup;
