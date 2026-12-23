import { useParams } from 'react-router-dom';
import { Divider, Grid, GridItem, PageSection, Stack, StackItem } from '@patternfly/react-core';

import { Tenants } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';

import TenantCredentialsCard from './TenantCredentialsCard';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceDetailHeader } from '../../Resource/ResourceDetailHeader';
import ResourceDetailsPage from '../../Resource/ResourceDetailsPage';
import { TENANTS_LIST_PATH, tenantDetailsPath } from '../routes';

const TenantCredentialsPage = () => {
  const { t } = useTranslation();
  const { id = '' } = useParams<{ id: string }>();
  const { data, isLoading, error, refetch } = useGetResource(
    Tenants,
    { id },
    { enabled: Boolean(id) },
  );
  const tenant = data?.object;

  return (
    <ResourceDetailsPage
      error={error}
      found={!!tenant}
      isLoading={isLoading}
      parentLabel={t('Tenants')}
      parentTo={TENANTS_LIST_PATH}
      refetch={refetch}
      resourceLabel={t('tenant')}
      cardCount={1}
    >
      {tenant && (
        <>
          <PageSection hasBodyWrapper={false}>
            <Stack hasGutter>
              <StackItem>
                <ResourceDetailHeader
                  parents={[
                    { to: TENANTS_LIST_PATH, label: t('Tenants') },
                    {
                      to: tenantDetailsPath(id),
                      label: tenant.metadata?.name ?? tenant.id,
                    },
                  ]}
                  resourceName={t('Breakglass credentials')}
                />
              </StackItem>
              <StackItem>
                <Divider />
              </StackItem>
            </Stack>
          </PageSection>
          <PageSection hasBodyWrapper={false}>
            <Grid hasGutter>
              <GridItem md={12}>
                <TenantCredentialsCard secretId={tenant.spec?.breakGlassCredentialsSecret?.id} />
              </GridItem>
            </Grid>
          </PageSection>
        </>
      )}
    </ResourceDetailsPage>
  );
};

export default TenantCredentialsPage;
