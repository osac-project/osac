import { useState } from 'react';
import {
  Badge,
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { QuotaLimitRequests } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import TenantCeilingTab from '@osac/ui-components/components/Quota/tabs/TenantCeilingTab';
import TenantProjectsTab from '@osac/ui-components/components/Quota/tabs/TenantProjectsTab';
import TenantRequestsTab from '@osac/ui-components/components/Quota/tabs/TenantRequestsTab';
import TenantThresholdsTab from '@osac/ui-components/components/Quota/tabs/TenantThresholdsTab';
import { pendingQuotaLimitRequestsFilter } from '@osac/ui-components/components/Quota/utils/quotaFilters';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type QuotasTabId = 'ceiling' | 'projects' | 'thresholds' | 'requests';

const TenantQuotasPage = () => {
  const { t } = useTranslation();
  const { tenantId, enabledServices } = useSession();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('ceiling');
  const { data: pending } = useListResource(
    QuotaLimitRequests,
    {
      filter: pendingQuotaLimitRequestsFilter(tenantId, enabledServices),
      limit: 100,
    },
    { enabled: tenantId !== '' },
  );
  const pendingCount = pending?.total ?? 0;

  return (
    <ListPage
      title={t('Quotas')}
      description={t(
        'Tenant ceiling, project limits, warning thresholds, and quota change requests.',
      )}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="tenant-quota-tabs"
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Tenant quota management')}
            role="region"
          >
            <Tab eventKey="ceiling" title={<TabTitleText>{t('Ceiling')}</TabTitleText>} />
            <Tab eventKey="projects" title={<TabTitleText>{t('Projects')}</TabTitleText>} />
            <Tab eventKey="thresholds" title={<TabTitleText>{t('Thresholds')}</TabTitleText>} />
            <Tab
              eventKey="requests"
              title={
                <>
                  <TabTitleText>{t('Requests')}</TabTitleText>
                  {pendingCount > 0 ? <Badge isRead>{pendingCount}</Badge> : null}
                </>
              }
            />
          </Tabs>
        </StackItem>
        <StackItem>
          <TabContent
            id="tenant-quota-tab-content"
            eventKey={activeTab}
            activeKey={activeTab}
            aria-label={t('Tenant quota tab content')}
          >
            <TabContentBody>
              {activeTab === 'ceiling' ? <TenantCeilingTab /> : null}
              {activeTab === 'projects' ? <TenantProjectsTab /> : null}
              {activeTab === 'thresholds' ? <TenantThresholdsTab /> : null}
              {activeTab === 'requests' ? <TenantRequestsTab /> : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantQuotasPage;
