import { Link } from 'react-router-dom';
import {
  Alert,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import type { Tenant, TenantBillingAssignment } from '@osac/types/private';

import { useTranslation } from '../../../../hooks/useTranslation';
import type { TenantBillingCreationWarningData } from '../../DetailsPage/TenantBillingCreationWarning';
import { tenantDetailsPath } from '../../routes';
import type { TenantBillingValidationMode } from '../validation';
import { TenantValues, isBillingStepModified } from '../values';

interface TenantReviewStepProps {
  tenant?: Tenant;
  initialValues: TenantValues;
  billingMode?: TenantBillingValidationMode;
  providerName?: string;
  currentAssignment?: TenantBillingAssignment;
  billingChoiceUnavailable?: boolean;
  billingLinkWarning?: TenantBillingCreationWarningData;
}

const TenantReviewStep = ({
  tenant,
  initialValues,
  billingMode = 'legacy',
  providerName,
  currentAssignment,
  billingChoiceUnavailable = false,
  billingLinkWarning,
}: TenantReviewStepProps) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<TenantValues>();
  const externalBillingId = values.externalBillingId;
  const additionalDomains = values.additionalDomains.filter(Boolean);
  const linksBilling = billingMode === 'configured' && values.billingChoice === 'link';
  const billingAccountLabel = providerName
    ? t('{{provider}} billing account', { provider: providerName })
    : t('Billing account');

  if (tenant) {
    const changes: Array<{ label: string; before: string; after: string }> = [];

    if (values.primaryDomain !== initialValues.primaryDomain) {
      changes.push({
        label: t('Primary email domain'),
        before: initialValues.primaryDomain,
        after: values.primaryDomain,
      });
    }

    const initialAdditionalDomains = initialValues.additionalDomains.filter(Boolean).join(', ');
    const nextAdditionalDomains = additionalDomains.join(', ');
    if (nextAdditionalDomains !== initialAdditionalDomains) {
      changes.push({
        label: t('Additional email domains'),
        before: initialAdditionalDomains,
        after: nextAdditionalDomains,
      });
    }

    if (isBillingStepModified(values, initialValues)) {
      // Linking takes the ID from the provider, so this save removes the stored one.
      if (linksBilling && initialValues.externalBillingId) {
        changes.push({
          label: t('External billing ID'),
          before: initialValues.externalBillingId,
          after: t('Removed (the billing account supplies it)'),
        });
      }
      if (currentAssignment && values.billingAccountId !== initialValues.billingAccountId) {
        changes.push({
          label: billingAccountLabel,
          before: initialValues.billingAccountName || '—',
          after: values.billingAccountName || '—',
        });
      } else if (
        !currentAssignment &&
        values.externalBillingId !== initialValues.externalBillingId &&
        (billingMode === 'legacy' || !linksBilling)
      ) {
        changes.push({
          label: t('External billing ID'),
          before: initialValues.externalBillingId,
          after: externalBillingId,
        });
      } else if (
        !currentAssignment &&
        (values.billingChoice !== initialValues.billingChoice ||
          values.billingAccountId !== initialValues.billingAccountId)
      ) {
        if (linksBilling && values.billingAccountId) {
          changes.push({
            label: billingAccountLabel,
            before: initialValues.billingAccountName || '—',
            after: values.billingAccountName || '—',
          });
        } else {
          changes.push({
            label: t('Billing'),
            before:
              initialValues.billingChoice === 'later'
                ? t('Set up billing later')
                : initialValues.billingAccountName || '—',
            after: values.billingChoice === 'later' ? t('Set up billing later') : '—',
          });
        }
      }
    }

    const hasBillingChoiceChange = changes.some(
      ({ label }) => label === billingAccountLabel || label === t('Billing'),
    );
    const hasExternalBillingIdChange = changes.some(
      ({ label }) => label === t('External billing ID'),
    );

    return (
      <Stack hasGutter>
        {billingLinkWarning && (
          <StackItem>
            <Alert variant="danger" isInline title={t('Billing account not linked')}>
              {billingLinkWarning.unrestoredExternalBillingId && (
                <p>
                  {t('The external billing ID {{billingId}} was not restored.', {
                    billingId: billingLinkWarning.unrestoredExternalBillingId,
                  })}
                </p>
              )}
              <p>{billingLinkWarning.message}</p>
              <p>
                {t(
                  'Retry Save to link the account again, or go back to Billing and choose Set up billing later to keep the external billing ID.',
                )}
              </p>
              {tenant && (
                <Link
                  to={tenantDetailsPath(tenant.id)}
                  state={{ billingCreationWarning: billingLinkWarning }}
                >
                  {t('View tenant details')}
                </Link>
              )}
            </Alert>
          </StackItem>
        )}
        <StackItem>
          <Content component="p">{t('Review your changes before saving.')}</Content>
        </StackItem>
        <StackItem>
          <Title headingLevel="h3" size="md">
            {t('Changes')}
          </Title>
        </StackItem>
        <StackItem>
          {changes.length === 0 ? (
            <Content component="p">
              {t('No changes yet. Update a step to see a before-and-after summary here.')}
            </Content>
          ) : (
            <DescriptionList isHorizontal isCompact aria-label={t('Tenant changes')}>
              {changes.map((change) => (
                <DescriptionListGroup key={change.label}>
                  <DescriptionListTerm>{change.label}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <span
                      className="pf-v6-u-text-color-subtle"
                      style={{ textDecoration: 'line-through' }}
                    >
                      {change.before || '—'}
                    </span>
                    {' → '}
                    <strong>{change.after || '—'}</strong>
                  </DescriptionListDescription>
                </DescriptionListGroup>
              ))}
            </DescriptionList>
          )}
        </StackItem>
        {billingMode !== 'legacy' && (!hasBillingChoiceChange || billingChoiceUnavailable) && (
          <>
            <StackItem>
              <Title headingLevel="h3" size="md">
                {t('Billing')}
              </Title>
            </StackItem>
            <StackItem>
              <DescriptionList isHorizontal isCompact aria-label={t('Billing choice')}>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Billing account')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {billingChoiceUnavailable ? (
                      t('Billing setup could not be checked.')
                    ) : currentAssignment ? (
                      <>
                        <span>{providerName}</span>
                        {' — '}
                        <span>{values.billingAccountName || t('Select a billing account')}</span>
                      </>
                    ) : linksBilling ? (
                      <>
                        <span>{providerName}</span>
                        {' — '}
                        <span>{values.billingAccountName || t('Select a billing account')}</span>
                      </>
                    ) : (
                      <>
                        {t('Set up billing later')}
                        {externalBillingId &&
                          !billingChoiceUnavailable &&
                          !hasExternalBillingIdChange && (
                            <>
                              <br />
                              {t('External billing ID')}: {externalBillingId}
                            </>
                          )}
                      </>
                    )}
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            </StackItem>
          </>
        )}
      </Stack>
    );
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">
          {t('Review your tenant and billing settings before registering.')}
        </Content>
      </StackItem>
      <StackItem>
        <DescriptionList isCompact aria-label={t('Tenant summary')}>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Tenant name')}</DescriptionListTerm>
            <DescriptionListDescription>{values.name || '—'}</DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Primary email domain')}</DescriptionListTerm>
            <DescriptionListDescription>{values.primaryDomain || '—'}</DescriptionListDescription>
          </DescriptionListGroup>
          {additionalDomains.length > 0 && (
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Additional email domains')}</DescriptionListTerm>
              <DescriptionListDescription>
                {additionalDomains.join(', ') || '—'}
              </DescriptionListDescription>
            </DescriptionListGroup>
          )}
          {billingMode !== 'legacy' && (
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Billing')}</DescriptionListTerm>
              <DescriptionListDescription>
                {linksBilling ? (
                  <>
                    <span>{providerName}</span>
                    {' — '}
                    <span>{values.billingAccountName || t('Select a billing account')}</span>
                  </>
                ) : (
                  t('Set up billing later')
                )}
              </DescriptionListDescription>
            </DescriptionListGroup>
          )}
          {(billingMode === 'legacy' || (!linksBilling && externalBillingId)) && (
            <DescriptionListGroup>
              <DescriptionListTerm>{t('External billing ID')}</DescriptionListTerm>
              <DescriptionListDescription>
                {externalBillingId || t('Not set — can add later')}
              </DescriptionListDescription>
            </DescriptionListGroup>
          )}
        </DescriptionList>
      </StackItem>
    </Stack>
  );
};

export default TenantReviewStep;
