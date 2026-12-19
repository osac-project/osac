import type { ReactNode } from 'react';
import {
  Alert,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { spendEligibilityLabelProps, spendStatusLabelProps } from './spendStatusLabel';
import SpendValueSourceLabel, { type SpendValueSource } from './SpendValueSourceLabel';
import {
  type SpendStatus,
  formatRemainingPercentage,
  formatSpendAge,
  formatSpendAmount,
  fundingModeLabel,
  isSpendStatusUnknown,
  unknownReasonLabel,
} from '../../api/v1/spend-status';
import { useTranslation } from '../../hooks/useTranslation';
import { Timestamp } from '../Primitives/Timestamp';
import { ResourceStatusLabel } from '../Resource/ResourceStatusLabel';

interface SpendStatusCardProps {
  status: SpendStatus;
}

const hasAmount = (amount: SpendStatus['balance']): boolean =>
  Boolean(amount?.amount?.trim() || amount?.currency?.trim());

const hasFundingMode = (mode: SpendStatus['funding_mode']): boolean =>
  mode === 'SPEND_FUNDING_MODE_PREPAID_WALLET' || mode === 'SPEND_FUNDING_MODE_POSTPAID_BUDGET';

const stateSource = (status: SpendStatus): SpendValueSource | undefined => {
  if (
    status.state === 'SPEND_STATE_FUNDED' ||
    status.state === 'SPEND_STATE_LOW' ||
    status.state === 'SPEND_STATE_DEPLETED'
  ) {
    return 'provider';
  }
  if (status.state === 'SPEND_STATE_UNKNOWN') {
    return status.unknown_reason === 'SPEND_UNKNOWN_REASON_PROVIDER_REPORTED'
      ? 'provider'
      : 'derived';
  }
  return undefined;
};

const eligibilitySource = (
  eligibility: SpendStatus['provisioning_eligibility'],
): SpendValueSource | undefined =>
  eligibility === 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE' ||
  eligibility === 'SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE' ||
  eligibility === 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN'
    ? 'derived'
    : undefined;

/**
 * One tenant's spend status. An unknown answer is shown with its reason and
 * never as a zero balance or a funded state.
 */
const SpendStatusCard = ({ status }: SpendStatusCardProps) => {
  const { t } = useTranslation();
  const unknown = isSpendStatusUnknown(status);
  const statusSource = stateSource(status);
  const provisioningSource = eligibilitySource(status.provisioning_eligibility);
  const sourced = (value: ReactNode, source: SpendValueSource) => (
    <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
      <FlexItem>{value}</FlexItem>
      <FlexItem>
        <SpendValueSourceLabel source={source} />
      </FlexItem>
    </Flex>
  );

  return (
    <Card component="article" aria-label={t('Spend status')} isFullHeight>
      <CardTitle>{t('Spend status')}</CardTitle>
      <CardBody>
        <Stack hasGutter>
          {unknown && (
            <StackItem>
              <Alert
                variant="warning"
                isInline
                title={t('Spend status is unknown')}
                aria-label={t('Spend status is unknown')}
              >
                {unknownReasonLabel(status.unknown_reason, t)}
              </Alert>
            </StackItem>
          )}
          <StackItem>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Tenant')}</DescriptionListTerm>
                <DescriptionListDescription>{status.tenant || '—'}</DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Funding mode')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {hasFundingMode(status.funding_mode)
                    ? sourced(fundingModeLabel(status.funding_mode, t), 'provider')
                    : fundingModeLabel(status.funding_mode, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Balance')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {hasAmount(status.balance)
                    ? sourced(formatSpendAmount(status.balance, t), 'provider')
                    : formatSpendAmount(status.balance, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Ceiling')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {hasAmount(status.ceiling)
                    ? sourced(formatSpendAmount(status.ceiling, t), 'provider')
                    : formatSpendAmount(status.ceiling, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Remaining')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {formatRemainingPercentage(status, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {statusSource ? (
                    sourced(
                      <ResourceStatusLabel {...spendStatusLabelProps(status.state, t)} />,
                      statusSource,
                    )
                  ) : (
                    <ResourceStatusLabel {...spendStatusLabelProps(status.state, t)} />
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Provisioning eligibility')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {provisioningSource ? (
                    sourced(
                      <ResourceStatusLabel
                        {...spendEligibilityLabelProps(status.provisioning_eligibility, t)}
                      />,
                      provisioningSource,
                    )
                  ) : (
                    <ResourceStatusLabel
                      {...spendEligibilityLabelProps(status.provisioning_eligibility, t)}
                    />
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Retrieved')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {status.retrieved_at ? (
                    sourced(<Timestamp value={status.retrieved_at} />, 'provider')
                  ) : (
                    <Timestamp value={status.retrieved_at} />
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Freshness')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {status.staleness
                    ? sourced(formatSpendAge(status.staleness, t), 'derived')
                    : formatSpendAge(status.staleness, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </StackItem>
        </Stack>
      </CardBody>
    </Card>
  );
};

export default SpendStatusCard;
