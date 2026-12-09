import {
  Button,
  Card,
  CardBody,
  CardTitle,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
} from '@patternfly/react-core';

import type { BillingAccount, TenantBillingAssignment } from '@osac/types/private';

import { PENDING_REMEDIATION_REASON } from './billingAssignment';
import { useTranslation } from '../../../hooks/useTranslation';

interface PendingBillingAssignmentPanelProps {
  assignment: TenantBillingAssignment;
  account?: BillingAccount;
  isSubmitting: boolean;
  onResubmit: (assignment: TenantBillingAssignment) => void;
}

const PendingBillingAssignmentPanel = ({
  assignment,
  account,
  isSubmitting,
  onResubmit,
}: PendingBillingAssignmentPanelProps) => {
  const { t } = useTranslation();
  const externalBillingAccountId = account?.status?.externalBillingAccountId;

  return (
    <Card component="section" aria-label={t('Billing assignment remediation')}>
      <CardTitle>{t('Billing verification requires action')}</CardTitle>
      <CardBody>
        <Content component="p">
          {t('Reason code: {{code}}', { code: PENDING_REMEDIATION_REASON })}
        </Content>
        <Content component="p">
          {t(
            "Set the account's native external ID field in the billing provider to the value shown below, then re-submit the assignment to re-verify.",
          )}
        </Content>
        <DescriptionList>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('External billing account ID')}</DescriptionListTerm>
            <DescriptionListDescription>
              {externalBillingAccountId || t('Not available')}
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
        <Button
          variant="primary"
          onClick={() => onResubmit(assignment)}
          isDisabled={isSubmitting}
          isLoading={isSubmitting}
        >
          {t('Re-submit assignment')}
        </Button>
      </CardBody>
    </Card>
  );
};

export default PendingBillingAssignmentPanel;
