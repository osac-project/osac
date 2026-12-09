import { useMemo } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  EmptyState,
  EmptyStateBody,
  Label,
  Spinner,
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import { ServiceTier } from '@osac/types';
import CatalogCreateDropdown from '@osac/ui-components/components/catalog/CatalogCreateDropdown';
import {
  type CatalogItemKind,
  catalogItemListPathForKind,
  catalogKindForServiceTier,
  enabledCatalogCreateKinds,
  isCatalogItemKind,
} from '@osac/ui-components/components/catalog/catalogItemDisplay';
import CatalogPageBody from '@osac/ui-components/components/catalog/CatalogPageBody';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useCatalogItemTotals } from '@osac/ui-components/hooks/use-catalog-item-totals';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { UserRole } from '@osac/ui-components/shellTypes';

const getPageDescription = (t: TFunction, enabledServices: ServiceTier[], role: UserRole) => {
  const hasBareMetal = enabledServices.includes(ServiceTier.BMAAS);
  const hasClusters = enabledServices.includes(ServiceTier.CAAS);
  const hasVirtualMachines = enabledServices.includes(ServiceTier.VMAAS);

  if (hasVirtualMachines && hasClusters && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines, clusters, or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines, clusters, or bare metal machines from published offerings.',
    );
  }

  if (hasVirtualMachines && hasClusters) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines or clusters, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines or clusters from published offerings.',
    );
  }

  if (hasVirtualMachines && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines or bare metal machines from published offerings.',
    );
  }

  if (hasClusters && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across clusters or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch clusters or bare metal machines from published offerings.',
    );
  }

  if (hasVirtualMachines) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for virtual machines, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch virtual machines from published offerings.');
  }

  if (hasClusters) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for clusters, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch clusters from published offerings.');
  }

  if (hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for bare metal machines, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch bare metal machines from published offerings.');
  }

  if (role === 'admin') {
    return t('Create catalog items from master templates, then attach them to tenants.');
  }
  return t('Browse catalog items and launch them from published offerings.');
};

// Priority order for the default resource type when the URL has none selected.
const CATALOG_SERVICE_TIER_PRIORITY: ServiceTier[] = [
  ServiceTier.BMAAS,
  ServiceTier.CAAS,
  ServiceTier.VMAAS,
];

const CATALOG_RESOURCE_TABS_ID = 'catalog-resource-type';
const catalogResourceTabPanelId = `${CATALOG_RESOURCE_TABS_ID}-panel`;

interface CatalogPageProps {
  routeKind?: CatalogItemKind;
}

const CatalogPage = ({ routeKind }: CatalogPageProps) => {
  const { enabledServices, role } = useSession();
  const { t } = useTranslation();
  const navigate = useNavigate();

  const defaultKind = useMemo<CatalogItemKind | undefined>(() => {
    for (const tier of CATALOG_SERVICE_TIER_PRIORITY) {
      if (enabledServices.includes(tier)) {
        return catalogKindForServiceTier(tier);
      }
    }
    return undefined;
  }, [enabledServices]);

  // Kind routes are wrapped in ServiceRoute, so routeKind is enabled by
  // construction; defaultKind only picks enabled tiers.
  const selectedKind = routeKind ?? defaultKind;
  const activeTabKey = selectedKind;

  const { error, bmsLoading, clustersLoading, vmsLoading, typeCounts } = useCatalogItemTotals();

  const pageDescription = getPageDescription(t, enabledServices, role);

  const canCreateCatalogItem =
    (role === 'admin' || role === 'tenant-admin') &&
    enabledCatalogCreateKinds(enabledServices).length > 0;

  return (
    <ListPage
      title={t('Catalog')}
      description={pageDescription}
      error={error}
      actions={
        canCreateCatalogItem ? <CatalogCreateDropdown enabledServices={enabledServices} /> : null
      }
    >
      <Stack hasGutter>
        {!selectedKind ? (
          <StackItem>
            <EmptyState titleText={t('No catalog items found')} headingLevel="h2">
              <EmptyStateBody>{t('No catalog services are enabled.')}</EmptyStateBody>
            </EmptyState>
          </StackItem>
        ) : (
          <>
            <StackItem>
              <Tabs
                id={CATALOG_RESOURCE_TABS_ID}
                activeKey={activeTabKey}
                onSelect={(_event, tier) => {
                  if (isCatalogItemKind(String(tier))) {
                    navigate(catalogItemListPathForKind(tier as CatalogItemKind));
                  }
                }}
                aria-label={t('catalog resource type')}
                role="region"
              >
                {enabledServices.includes(ServiceTier.BMAAS) ? (
                  <Tab
                    eventKey={'bm'}
                    tabContentId={catalogResourceTabPanelId}
                    title={
                      <TabTitleText>
                        {t('Bare Metal Machines')}{' '}
                        {bmsLoading ? (
                          <Spinner className="pf-v6-u-ml-xs" size="sm" />
                        ) : (
                          <Label isCompact>{typeCounts[ServiceTier.BMAAS]}</Label>
                        )}
                      </TabTitleText>
                    }
                  />
                ) : null}
                {enabledServices.includes(ServiceTier.CAAS) ? (
                  <Tab
                    eventKey={'cluster'}
                    tabContentId={catalogResourceTabPanelId}
                    title={
                      <TabTitleText>
                        {t('Clusters')}{' '}
                        {clustersLoading ? (
                          <Spinner className="pf-v6-u-ml-xs" size="sm" />
                        ) : (
                          <Label isCompact>{typeCounts[ServiceTier.CAAS]}</Label>
                        )}
                      </TabTitleText>
                    }
                  />
                ) : null}
                {enabledServices.includes(ServiceTier.VMAAS) ? (
                  <Tab
                    eventKey={'vm'}
                    tabContentId={catalogResourceTabPanelId}
                    title={
                      <TabTitleText>
                        {t('Virtual Machines')}{' '}
                        {vmsLoading ? (
                          <Spinner className="pf-v6-u-ml-xs" size="sm" />
                        ) : (
                          <Label isCompact>{typeCounts[ServiceTier.VMAAS]}</Label>
                        )}
                      </TabTitleText>
                    }
                  />
                ) : null}
              </Tabs>
            </StackItem>
            <StackItem>
              <TabContent
                id={catalogResourceTabPanelId}
                eventKey={activeTabKey}
                activeKey={activeTabKey}
                aria-label={t('catalog resource type listing')}
              >
                <TabContentBody>
                  <CatalogPageBody routeKind={selectedKind} />
                </TabContentBody>
              </TabContent>
            </StackItem>
          </>
        )}
      </Stack>
    </ListPage>
  );
};

export default CatalogPage;
