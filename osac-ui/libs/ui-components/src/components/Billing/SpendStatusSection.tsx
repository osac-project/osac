import { useState } from 'react';
import {
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import SpendStatusCard from './SpendStatusCard';
import { useSpendStatus } from '../../api/v1/spend-status';
import { useTranslation } from '../../hooks/useTranslation';
import ListPageBody from '../Page/ListPageBody';
import QueryErrorState from '../Resource/QueryErrorState';
import { SubtleContent } from '../SubtleContent/SubtleContent';

export interface SpendStatusTenantOption {
  id: string;
  name: string;
}

interface SpendStatusSectionProps {
  tenants: SpendStatusTenantOption[];
}

/**
 * Reads one selected tenant's spend status on demand. Nothing is fetched
 * until an administrator picks a tenant, so opening the Billing page does not
 * issue a provider read per tenant.
 */
const SpendStatusSection = ({ tenants }: SpendStatusSectionProps) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const [selectedTenantId, setSelectedTenantId] = useState<string | undefined>(undefined);
  const selectedTenant = tenants.find((tenant) => tenant.id === selectedTenantId);
  const statusQuery = useSpendStatus(selectedTenantId);

  const renderBody = () => {
    if (!selectedTenant) {
      return (
        <SubtleContent component="p">
          {t('Select a tenant to read its spend status.')}
        </SubtleContent>
      );
    }
    if (statusQuery.isLoading) {
      return <ListPageBody isLoading />;
    }
    if (statusQuery.error) {
      return (
        <QueryErrorState
          error={statusQuery.error}
          title={t('Could not read the spend status')}
          onRetry={() => void statusQuery.refetch()}
        />
      );
    }
    return statusQuery.data ? <SpendStatusCard status={statusQuery.data} /> : null;
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="xl">
          {t('Spend status')}
        </Title>
      </StackItem>
      <StackItem>
        <Select
          isOpen={isOpen}
          selected={selectedTenantId}
          onOpenChange={setIsOpen}
          onSelect={(_event, value) => {
            setSelectedTenantId(String(value));
            setIsOpen(false);
          }}
          shouldFocusToggleOnSelect
          toggle={(toggleRef) => (
            <MenuToggle
              ref={toggleRef}
              onClick={() => setIsOpen((open) => !open)}
              isExpanded={isOpen}
              aria-label={t('Select a tenant for spend status')}
            >
              {selectedTenant?.name ?? t('Select a tenant')}
            </MenuToggle>
          )}
        >
          <SelectList>
            {tenants.map((tenant) => (
              <SelectOption
                key={tenant.id}
                value={tenant.id}
                isSelected={selectedTenantId === tenant.id}
              >
                {tenant.name}
              </SelectOption>
            ))}
          </SelectList>
        </Select>
      </StackItem>
      <StackItem>{renderBody()}</StackItem>
    </Stack>
  );
};

export default SpendStatusSection;
