import { useState } from 'react';
import { EmptyState, EmptyStateBody, ExpandableSection } from '@patternfly/react-core';

import type { BillingAccount } from '@osac/types/private';

import BillingAccountsTable from './BillingAccountsTable';
import { useTranslation } from '../../../hooks/useTranslation';
import ListPageBody from '../../Page/ListPageBody';
import QueryErrorState from '../../Resource/QueryErrorState';

interface BillingAccountsSectionProps {
  accounts: BillingAccount[];
  accountsError: unknown;
  accountsLoading: boolean;
  providerName: string;
}

const BillingAccountsSection = ({
  accounts,
  accountsError,
  accountsLoading,
  providerName,
}: BillingAccountsSectionProps) => {
  const { t } = useTranslation();
  const [isExpanded, setIsExpanded] = useState(false);

  if (accountsError) {
    return <QueryErrorState title={t('Could not load billing accounts')} error={accountsError} />;
  }

  const countLabel = accountsLoading ? undefined : accounts.length;
  const toggleText =
    countLabel === undefined ? t('Billing accounts') : `${t('Billing accounts')} (${countLabel})`;

  const renderContent = () => {
    if (accountsLoading) {
      return <ListPageBody isLoading />;
    }
    if (accounts.length === 0) {
      return (
        <EmptyState titleText={t('No billing accounts found')} headingLevel="h3">
          <EmptyStateBody>
            {t(
              'No accounts were discovered from {{provider}}. This list refreshes automatically.',
              {
                provider: providerName,
              },
            )}
          </EmptyStateBody>
        </EmptyState>
      );
    }
    return <BillingAccountsTable accounts={accounts} />;
  };

  return (
    <ExpandableSection
      isExpanded={isExpanded}
      onToggle={(_event, expanded) => setIsExpanded(expanded)}
      toggleText={toggleText}
      toggleWrapper="h2"
    >
      {renderContent()}
    </ExpandableSection>
  );
};

export default BillingAccountsSection;
