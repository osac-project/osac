import { useEffect, useMemo, useState } from 'react';
import {
  EmptyState,
  EmptyStateBody,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';
import BuildingIcon from '@patternfly/react-icons/dist/esm/icons/building-icon';

import { QuotaScope } from '@osac/types';
import { Tenants } from '@osac/types/private';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import { useQuotaDimensions, useQuotaUsage } from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QuotaDefaultsTable from '@osac/ui-components/components/Quota/QuotaDefaultsTable';
import QuotaLimitsTable from '@osac/ui-components/components/Quota/QuotaLimitsTable';
import QuotaRequestsTable from '@osac/ui-components/components/Quota/QuotaRequestsTable';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type QuotasTabId = 'defaults' | 'tenants' | 'requests';

const ProviderQuotasPage = () => {
  const { t } = useTranslation();
  const dimensions = useQuotaDimensions();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('defaults');
  const [selectedTenant, setSelectedTenant] = useState('');
  const [tenantMenuOpen, setTenantMenuOpen] = useState(false);

  const {
    data: tenantsReply,
    isLoading: tenantsLoading,
    error: tenantsError,
  } = useListAllResources(Tenants);

  const tenants = useMemo(
    () =>
      (tenantsReply?.items ?? []).filter((tenant) => {
        const name = tenant.metadata?.name ?? '';
        return name !== '' && name !== 'shared' && name !== 'system';
      }),
    [tenantsReply?.items],
  );

  useEffect(() => {
    if (tenants.length === 0) {
      setSelectedTenant('');
      return;
    }
    if (!tenants.some((tenant) => tenant.metadata?.name === selectedTenant)) {
      setSelectedTenant(tenants[0].metadata?.name ?? '');
    }
  }, [selectedTenant, tenants]);

  const { data: usage, isLoading: usageLoading, error: usageError } = useQuotaUsage(selectedTenant);

  return (
    <ListPage
      title={t('Quotas')}
      description={t(
        'Default limits, tenant overrides, capacity use, and increase requests across the platform.',
      )}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Provider quota management')}
          >
            <Tab eventKey="defaults" title={<TabTitleText>{t('Defaults')}</TabTitleText>}>
              <QuotaDefaultsTable dimensions={dimensions} />
            </Tab>
            <Tab eventKey="tenants" title={<TabTitleText>{t('Tenants')}</TabTitleText>}>
              <ListPageBody
                isLoading={tenantsLoading || usageLoading}
                error={tenantsError ?? usageError}
              >
                {tenants.length === 0 ? (
                  <EmptyState titleText={t('No tenants found')} headingLevel="h2">
                    <EmptyStateBody>{t('No tenants are available yet.')}</EmptyStateBody>
                  </EmptyState>
                ) : (
                  <QuotaLimitsTable
                    tenant={selectedTenant}
                    project=""
                    scope={QuotaScope.TENANT}
                    usageDimensions={usage?.dimensions ?? []}
                    dimensions={dimensions}
                    canEdit
                    toolbarStart={
                      <Select
                        isOpen={tenantMenuOpen}
                        selected={selectedTenant}
                        onOpenChange={setTenantMenuOpen}
                        onSelect={(_event, value) => {
                          setSelectedTenant(String(value));
                          setTenantMenuOpen(false);
                        }}
                        shouldFocusToggleOnSelect
                        toggle={(ref) => (
                          <MenuToggle
                            ref={ref}
                            id="provider-quota-tenant"
                            onClick={() => setTenantMenuOpen((open) => !open)}
                            isExpanded={tenantMenuOpen}
                            isFullWidth
                            icon={<BuildingIcon />}
                            aria-label={t('Select tenant')}
                          >
                            {selectedTenant
                              ? t('Tenant: {{tenant}}', { tenant: selectedTenant })
                              : t('Select tenant')}
                          </MenuToggle>
                        )}
                      >
                        <SelectList>
                          {tenants.map((tenant) => {
                            const name = tenant.metadata?.name ?? '';
                            return (
                              <SelectOption
                                key={name}
                                value={name}
                                isSelected={name === selectedTenant}
                              >
                                {name}
                              </SelectOption>
                            );
                          })}
                        </SelectList>
                      </Select>
                    }
                  />
                )}
              </ListPageBody>
            </Tab>
            <Tab eventKey="requests" title={<TabTitleText>{t('Requests')}</TabTitleText>}>
              <QuotaRequestsTable canReview canWithdraw={false} />
            </Tab>
          </Tabs>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default ProviderQuotasPage;
