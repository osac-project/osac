import { useEffect, useMemo, useState } from 'react';
import {
  Alert,
  Card,
  CardBody,
  Content,
  FormSelect,
  FormSelectOption,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { QuotaScope } from '@osac/types';
import { Tenants } from '@osac/types/private';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import { useQuotaDimensionSources, useQuotaUsage } from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QuotaAttention from '@osac/ui-components/components/Quota/QuotaAttention';
import QuotaDefaultsMatrix from '@osac/ui-components/components/Quota/QuotaDefaultsMatrix';
import { describeQuotaDimension } from '@osac/ui-components/components/Quota/quotaDimensions';
import QuotaLimitsEditor from '@osac/ui-components/components/Quota/QuotaLimitsEditor';
import QuotaMeasuresTable from '@osac/ui-components/components/Quota/QuotaMeasuresTable';
import QuotaRequestsTable from '@osac/ui-components/components/Quota/QuotaRequestsTable';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

type QuotasTabId = 'defaults' | 'tenants' | 'requests';

const ProviderQuotasPage = () => {
  const { t } = useTranslation();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('defaults');
  const [selectedTenant, setSelectedTenant] = useState('');
  const { dimensions: sourceDimensions, error: sourceError } = useQuotaDimensionSources();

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
    if (!selectedTenant && tenants.length > 0) {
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
      <ListPageBody isLoading={tenantsLoading} error={tenantsError}>
        {sourceError ? (
          <Alert isInline variant="danger" title={t('Failed to load quota dimensions')}>
            {getErrorMessage(sourceError)}
          </Alert>
        ) : null}
        {/* The page section is a column flex container; without a block wrapper the tab list collapses to its border. */}
        <div>
          <Tabs
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Provider quota management')}
          >
            <Tab eventKey="defaults" title={<TabTitleText>{t('Defaults')}</TabTitleText>}>
              <Card>
                <CardBody>
                  <QuotaDefaultsMatrix dimensions={sourceDimensions} />
                </CardBody>
              </Card>
            </Tab>
            <Tab eventKey="tenants" title={<TabTitleText>{t('Tenants')}</TabTitleText>}>
              <Stack hasGutter>
                <StackItem>
                  <Card>
                    <CardBody>
                      <Content component="p">{t('Tenant')}</Content>
                      <FormSelect
                        id="provider-quota-tenant"
                        value={selectedTenant}
                        onChange={(_event, value) => setSelectedTenant(value)}
                        aria-label={t('Select tenant')}
                      >
                        {tenants.map((tenant) => {
                          const name = tenant.metadata?.name ?? '';
                          return <FormSelectOption key={name} value={name} label={name} />;
                        })}
                      </FormSelect>
                      {usage ? (
                        <Content component="p">
                          {usage.dimensions
                            .filter((dimension) =>
                              ['compute.vcpus', 'compute.memory_gib', 'images.count'].includes(
                                dimension.dimension,
                              ),
                            )
                            .map((dimension) => {
                              const info = describeQuotaDimension(dimension.dimension);
                              return `${info.label} ${dimension.usage.toString()}/${dimension.limit.toString()} ${info.unit}`;
                            })
                            .join(' · ')}
                        </Content>
                      ) : null}
                    </CardBody>
                  </Card>
                </StackItem>
                <StackItem>
                  <Card>
                    <CardBody>
                      {usageLoading ? (
                        <Content component="p">{t('Loading usage…')}</Content>
                      ) : usageError ? (
                        <Content component="p">
                          {t('Failed to load usage: {{error}}', {
                            error: getErrorMessage(usageError),
                          })}
                        </Content>
                      ) : (
                        <Stack hasGutter>
                          <StackItem>
                            <QuotaAttention dimensions={usage?.dimensions ?? []} />
                          </StackItem>
                          <StackItem>
                            <QuotaMeasuresTable dimensions={usage?.dimensions ?? []} />
                          </StackItem>
                        </Stack>
                      )}
                    </CardBody>
                  </Card>
                </StackItem>
                <StackItem>
                  <Card>
                    <CardBody>
                      <QuotaLimitsEditor
                        key={selectedTenant}
                        dimensions={sourceDimensions}
                        tenant={selectedTenant}
                        project=""
                        scope={QuotaScope.TENANT}
                        canEdit
                        title={t('Tenant overrides')}
                        description={t(
                          'An override caps the whole tenant. It takes precedence over the default limit and applies to every project.',
                        )}
                        usageDimensions={usage?.dimensions ?? []}
                      />
                    </CardBody>
                  </Card>
                </StackItem>
              </Stack>
            </Tab>
            <Tab eventKey="requests" title={<TabTitleText>{t('Requests')}</TabTitleText>}>
              <Card>
                <CardBody>
                  <QuotaRequestsTable canReview canWithdraw={false} />
                </CardBody>
              </Card>
            </Tab>
          </Tabs>
        </div>
      </ListPageBody>
    </ListPage>
  );
};

export default ProviderQuotasPage;
