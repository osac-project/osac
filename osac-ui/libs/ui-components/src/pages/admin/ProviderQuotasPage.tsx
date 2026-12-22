import { useState } from 'react';
import {
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import ListPage from '@osac/ui-components/components/Page/ListPage';
import ProviderDefaultsTab from '@osac/ui-components/components/Quota/tabs/ProviderDefaultsTab';
import ProviderRequestsTab from '@osac/ui-components/components/Quota/tabs/ProviderRequestsTab';
import ProviderTenantsTab from '@osac/ui-components/components/Quota/tabs/ProviderTenantsTab';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type QuotasTabId = 'defaults' | 'tenants' | 'requests';

const ProviderQuotasPage = () => {
  const { t } = useTranslation();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('defaults');

  return (
    <ListPage
      title={t('Quotas')}
      description={t(
        'Default limits, tenant overrides, capacity use, and quota change requests across the platform.',
      )}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="provider-quota-tabs"
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Provider quota management')}
            role="region"
          >
            <Tab eventKey="defaults" title={<TabTitleText>{t('Defaults')}</TabTitleText>} />
            <Tab eventKey="tenants" title={<TabTitleText>{t('Tenants')}</TabTitleText>} />
            <Tab eventKey="requests" title={<TabTitleText>{t('Requests')}</TabTitleText>} />
          </Tabs>
        </StackItem>
        <StackItem>
          <TabContent
            id="provider-quota-tab-content"
            eventKey={activeTab}
            activeKey={activeTab}
            aria-label={t('Provider quota tab content')}
          >
            <TabContentBody>
              {activeTab === 'defaults' ? <ProviderDefaultsTab /> : null}
              {activeTab === 'tenants' ? <ProviderTenantsTab /> : null}
              {activeTab === 'requests' ? <ProviderRequestsTab /> : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default ProviderQuotasPage;
