import { useEffect, useState } from 'react';
import type { MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Label,
  Spinner,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import { PriceEstimateStatus, PriceEstimatesCreateRequestSchema } from '@osac/types';
import { formatEstimateAmounts } from '@osac/ui-components/components/catalog/catalogItemDerivedRates';
import {
  priceEstimateErrorReason,
  usePriceEstimate,
} from '@osac/ui-components/components/ProvisioningWizard/price-estimate';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface PriceEstimateProps {
  request?: MessageInitShape<typeof PriceEstimatesCreateRequestSchema>;
  isActive: boolean;
  priceMayVary?: boolean;
  pricesCatalogStorage?: boolean;
}

const ESTIMATE_DEBOUNCE_MS = 400;

const estimateFailureMessage = (t: TFunction, error: unknown): string | undefined => {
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

const PriceEstimate = ({
  request,
  isActive,
  priceMayVary = false,
  pricesCatalogStorage = false,
}: PriceEstimateProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const isAdmin = role === 'admin';
  const serviceCase = request?.configuration?.service?.case;
  const isSupportedService = serviceCase === 'computeInstance' || serviceCase === 'cluster';
  const requestKey = request && isSupportedService ? JSON.stringify(request) : undefined;
  const [debouncedRequestKey, setDebouncedRequestKey] = useState<string>();

  useEffect(() => {
    if (!isActive || isAdmin || !requestKey) {
      setDebouncedRequestKey(undefined);
      return undefined;
    }
    const timeout = window.setTimeout(
      () => setDebouncedRequestKey(requestKey),
      ESTIMATE_DEBOUNCE_MS,
    );
    return () => window.clearTimeout(timeout);
  }, [isAdmin, isActive, requestKey]);

  const estimate = usePriceEstimate(
    request,
    requestKey,
    isActive &&
      !isAdmin &&
      isSupportedService &&
      !!requestKey &&
      debouncedRequestKey === requestKey,
  );

  if (!isActive || isAdmin || (request && !isSupportedService)) {
    return null;
  }

  const price = estimate.data?.object;
  const amounts =
    !estimate.error && price?.status === PriceEstimateStatus.CURRENT && price.components.length > 0
      ? formatEstimateAmounts(price.hourlyAmount, price.monthlyAmount, price.currencyCode)
      : undefined;
  const failure = estimate.error ? estimateFailureMessage(t, estimate.error) : undefined;
  if (estimate.error && failure === undefined) {
    return null;
  }

  const isWaitingForDebounce = !!request && debouncedRequestKey !== requestKey;
  const isLoading = !!request && (isWaitingForDebounce || estimate.isPending);
  if (request && !isLoading && !amounts && !failure) {
    return null;
  }

  return (
    <DescriptionList isCompact aria-label={t('Estimated Rate')}>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Estimated Rate')}</DescriptionListTerm>
        <DescriptionListDescription>
          {isLoading ? (
            <Spinner size="md" aria-label={t('Loading estimate')} />
          ) : amounts ? (
            <Flex direction={{ default: 'column' }} gap={{ default: 'gapXs' }}>
              <FlexItem>
                <Flex flexWrap={{ default: 'wrap' }} gap={{ default: 'gapXs' }}>
                  <FlexItem>
                    {t('{{hourly}}/hr · {{monthly}}/mo per instance', {
                      hourly: amounts.hourly,
                      monthly: amounts.monthly,
                    })}
                  </FlexItem>
                  {priceMayVary ? (
                    <FlexItem>
                      <Label color="orange" isCompact>
                        {t('Price may vary')}
                      </Label>
                    </FlexItem>
                  ) : null}
                </Flex>
              </FlexItem>
              {pricesCatalogStorage ? (
                <FlexItem>
                  {t(
                    'The estimate prices the catalog or template boot disk and image, not the selections below.',
                  )}
                </FlexItem>
              ) : null}
            </Flex>
          ) : failure ? (
            failure
          ) : (
            t('Complete all required selections to see an estimate.')
          )}
        </DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

export default PriceEstimate;
