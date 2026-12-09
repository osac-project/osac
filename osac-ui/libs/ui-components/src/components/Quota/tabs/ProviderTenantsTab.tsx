import { useEffect, useMemo, useState } from 'react';
import {
  EmptyState,
  EmptyStateBody,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
} from '@patternfly/react-core';
import BuildingIcon from '@patternfly/react-icons/dist/esm/icons/building-icon';

import { QuotaScope, QuotaUsage } from '@osac/types';
import { Tenants } from '@osac/types/private';
import { useGetResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaLimitsTable from '../tables/QuotaLimitsTable';
import { filterQuotaDimensions, quotaDimensionCatalog } from '../utils/quotaDimensions';

const ProviderTenantsTab = () => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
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

  const {
    data: usageReply,
    isLoading: usageLoading,
    error: usageError,
  } = useGetResource(QuotaUsage, { tenant: selectedTenant }, { enabled: selectedTenant !== '' });
  const dimensions = useMemo(
    () => filterQuotaDimensions(quotaDimensionCatalog(), enabledServices),
    [enabledServices],
  );

  return (
    <ListPageBody isLoading={tenantsLoading || usageLoading} error={tenantsError ?? usageError}>
      {tenants.length === 0 ? (
        <EmptyState titleText={t('No tenants found')} headingLevel="h2">
          <EmptyStateBody>{t('No tenants are available yet.')}</EmptyStateBody>
        </EmptyState>
      ) : (
        <QuotaLimitsTable
          tenant={selectedTenant}
          project=""
          scope={QuotaScope.TENANT}
          usageDimensions={usageReply?.report?.dimensions ?? []}
          dimensions={dimensions}
          canEdit
          externalLoading={usageLoading}
          externalError={usageError}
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
                    <SelectOption key={name} value={name} isSelected={name === selectedTenant}>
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
  );
};

export default ProviderTenantsTab;
