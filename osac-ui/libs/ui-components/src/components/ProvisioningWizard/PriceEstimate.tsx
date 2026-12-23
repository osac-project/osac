import { useEffect, useState } from 'react';
import type { MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import {
  Alert,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  ExpandableSection,
  Spinner,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import { PriceEstimateStatus, PriceEstimatesCreateRequestSchema } from '@osac/types';
import { BillingProviderState, BillingProviderStatuses } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import {
  priceEstimateErrorReason,
  usePriceEstimate,
} from '@osac/ui-components/api/v1/price-estimate';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface PriceEstimateProps {
  request?: MessageInitShape<typeof PriceEstimatesCreateRequestSchema>;
  isActive: boolean;
}

const ESTIMATE_DEBOUNCE_MS = 400;

const currencyAmount = (currencyCode: string, amount: string): string => {
  try {
    return new Intl.NumberFormat(undefined, {
      style: 'currency',
      currency: currencyCode,
    }).format(amount as unknown as number);
  } catch (error) {
    if (error instanceof RangeError) {
      return `${amount} ${currencyCode}`;
    }
    throw error;
  }
};

const unavailableReason = (t: TFunction, error: unknown) => {
  switch (priceEstimateErrorReason(error)) {
    case 'BILLING_NOT_CONFIGURED':
      return undefined;
    case 'BILLING_COVERAGE_UNAVAILABLE':
      return t('Pricing information is temporarily unavailable.');
    case 'BILLING_ACCOUNT_UNAVAILABLE':
      return t('No active billing account is available for this estimate.');
    case 'BILLING_COVERAGE_GAP':
      return t('Pricing information is incomplete for this configuration.');
    case 'BILLING_RATE_AMBIGUOUS':
      return t('More than one pricing rate matches this configuration.');
    case 'BILLING_CURRENCY_MISMATCH':
      return t('The selected pricing rates use a different currency.');
    case 'BILLING_CURRENCY_UNRESOLVED':
      return t('The pricing currency could not be determined.');
    case 'BILLING_RATE_SHAPE_UNSUPPORTED':
      return t('Pricing for this configuration cannot be estimated.');
    case 'UNSUPPORTED_SERVICE':
      return t('Estimates are available only for virtual machines and clusters.');
    default:
      if (error instanceof ConnectError && error.code === Code.PermissionDenied) {
        return t('You do not have permission to estimate this configuration.');
      }
      return t(
        'An estimate is not available for this configuration right now. Review your selections or try again later.',
      );
  }
};

const PriceEstimate = ({ request, isActive }: PriceEstimateProps) => {
  const { t } = useTranslation();
  const { allowed: canReadBillingStatus } = usePermissions(BillingProviderStatuses, 'get');
  const billingStatus = useGetResource(
    BillingProviderStatuses,
    {},
    {
      enabled: isActive && canReadBillingStatus,
    },
  );
  const isBillingConfigured =
    billingStatus.data?.object?.state !== undefined &&
    billingStatus.data.object.state !== BillingProviderState.NOT_CONFIGURED;
  const serviceCase = request?.configuration?.service?.case;
  const isSupportedService = serviceCase === 'computeInstance' || serviceCase === 'cluster';
  const requestKey = request && isSupportedService ? JSON.stringify(request) : undefined;
  const [debouncedRequestKey, setDebouncedRequestKey] = useState<string>();

  useEffect(() => {
    if (!isActive || !requestKey) {
      setDebouncedRequestKey(undefined);
      return undefined;
    }
    const timeout = window.setTimeout(
      () => setDebouncedRequestKey(requestKey),
      ESTIMATE_DEBOUNCE_MS,
    );
    return () => window.clearTimeout(timeout);
  }, [isActive, requestKey]);

  const estimate = usePriceEstimate(
    request,
    requestKey,
    isActive &&
      isBillingConfigured &&
      isSupportedService &&
      !!requestKey &&
      debouncedRequestKey === requestKey,
  );

  if (
    !isActive ||
    (request && !isSupportedService) ||
    !canReadBillingStatus ||
    billingStatus.error
  ) {
    return null;
  }
  if (billingStatus.data?.object?.state === BillingProviderState.NOT_CONFIGURED) {
    return null;
  }
  if (billingStatus.isPending) {
    return null;
  }

  const price = estimate.data?.object;
  const isCurrent =
    price?.status === PriceEstimateStatus.CURRENT &&
    !!price.currencyCode.trim() &&
    !!price.hourlyAmount.trim() &&
    !!price.monthlyAmount.trim() &&
    price.components.length > 0 &&
    price.components.every(
      (component) => !!component.hourlyAmount.trim() && !!component.monthlyAmount.trim(),
    );
  const isWaitingForDebounce = !!request && debouncedRequestKey !== requestKey;
  const isLoading = !!request && (isWaitingForDebounce || estimate.isPending);
  const reason = unavailableReason(t, estimate.error);
  if (reason === undefined) {
    return null;
  }
  const message = request ? reason : t('Complete all required selections to see an estimate.');

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h3">{t('Estimated cost')}</Title>
      </StackItem>
      {isLoading ? (
        <StackItem>
          <Spinner size="md" aria-label={t('Loading estimate')} />
        </StackItem>
      ) : isCurrent && price ? (
        <>
          <StackItem>
            <Title headingLevel="h4">
              {t('Est. {{amount}}/hr', {
                amount: currencyAmount(price.currencyCode, price.hourlyAmount),
              })}
            </Title>
            <DescriptionList isHorizontal isCompact aria-label={t('Estimated cost details')}>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Hourly estimate (OSAC-derived)')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {currencyAmount(price.currencyCode, price.hourlyAmount)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Monthly estimate (OSAC-derived)')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {currencyAmount(price.currencyCode, price.monthlyAmount)}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </StackItem>
          <StackItem>
            <ExpandableSection toggleText={t('Component breakdown')} toggleWrapper="h4">
              <DescriptionList isHorizontal isCompact aria-label={t('Component breakdown')}>
                {price.components.map((component, index) => (
                  <DescriptionListGroup key={`${component.description}-${index}`}>
                    <DescriptionListTerm>
                      {component.description || t('Component')}
                    </DescriptionListTerm>
                    <DescriptionListDescription>
                      {t('{{hourly}}/hr · {{monthly}}/month', {
                        hourly: currencyAmount(price.currencyCode, component.hourlyAmount),
                        monthly: currencyAmount(price.currencyCode, component.monthlyAmount),
                      })}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                ))}
              </DescriptionList>
            </ExpandableSection>
          </StackItem>
          <StackItem>
            <Alert variant="info" isInline title={t('About this estimate')}>
              {t(
                'Hourly and monthly amounts are OSAC-derived; a month is 730 hours by OSAC convention. This is a prospective estimate, not a provider quote, charge, invoice, or tenant contract price.',
              )}
            </Alert>
          </StackItem>
        </>
      ) : (
        <StackItem>
          <Alert variant="warning" isInline title={t('Estimate unavailable')}>
            {message}
          </Alert>
        </StackItem>
      )}
    </Stack>
  );
};

export default PriceEstimate;
