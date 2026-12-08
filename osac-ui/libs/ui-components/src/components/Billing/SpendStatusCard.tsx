import {
  Alert,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { spendEligibilityLabelProps, spendStatusLabelProps } from './spendStatusLabel';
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

/**
 * One tenant's spend status. An unknown answer is shown with its reason and
 * never as a zero balance or a funded state.
 */
const SpendStatusCard = ({ status }: SpendStatusCardProps) => {
  const { t } = useTranslation();
  const unknown = isSpendStatusUnknown(status);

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
                  {fundingModeLabel(status.funding_mode, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Balance')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {formatSpendAmount(status.balance, t)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Ceiling')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {formatSpendAmount(status.ceiling, t)}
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
                  <ResourceStatusLabel {...spendStatusLabelProps(status.status, t)} />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Provisioning eligibility')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <ResourceStatusLabel
                    {...spendEligibilityLabelProps(status.provisioning_eligibility, t)}
                  />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Retrieved')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={status.retrieved_at} />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Freshness')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {formatSpendAge(status.staleness, t)}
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
