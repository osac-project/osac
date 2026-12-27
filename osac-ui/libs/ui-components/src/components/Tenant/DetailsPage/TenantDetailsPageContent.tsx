import { Link } from 'react-router-dom';
import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  Flex,
  FlexItem,
  Grid,
  GridItem,
  List,
  ListItem,
  PageSection,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { TENANTS_LIST_PATH, tenantBreakglassCredentialsPath } from '../routes';
import TenantBillingCreationWarning, {
  type TenantBillingCreationWarningData,
} from './TenantBillingCreationWarning';
import TenantBillingDescription from './TenantBillingDescription';
import TenantSetup from './TenantSetup';
import { useTranslation } from '../../../hooks/useTranslation';
import { displayValue } from '../../../utils/detailFormatters';
import { Timestamp } from '../../Primitives/Timestamp';
import { ResourceDetailHeader } from '../../Resource/ResourceDetailHeader';
import TenantActionsMenu from '../TenantActionsMenu';
import { showsFreeTextBillingId } from '../tenantBilling';
import { getTenantSetupSteps } from '../tenantSetupSteps';
import TenantStatusLabel from '../TenantStatusLabel';
import type { TenantBilling } from '../useTenantBilling';

interface TenantDetailsPageContentProps {
  tenant: Tenant;
  billing: TenantBilling;
  billingCreationWarning?: TenantBillingCreationWarningData;
}

const TenantDetailsPageContent = ({
  tenant,
  billing,
  billingCreationWarning,
}: TenantDetailsPageContentProps) => {
  const { t } = useTranslation();
  const setupSteps = getTenantSetupSteps(tenant, billing, t);

  return (
    <>
      <PageSection hasBodyWrapper={false}>
        <Stack hasGutter>
          <StackItem>
            <Flex
              justifyContent={{ default: 'justifyContentSpaceBetween' }}
              alignItems={{ default: 'alignItemsFlexStart' }}
              flexWrap={{ default: 'wrap' }}
              spaceItems={{ default: 'spaceItemsMd' }}
            >
              <FlexItem>
                <ResourceDetailHeader
                  parents={[{ to: TENANTS_LIST_PATH, label: t('Tenants') }]}
                  resourceName={tenant.metadata?.name ?? tenant.id}
                  titleAddon={<TenantStatusLabel tenant={tenant} />}
                />
              </FlexItem>
              <FlexItem>
                <TenantActionsMenu tenant={tenant} isDetailsPage />
              </FlexItem>
            </Flex>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
        </Stack>
      </PageSection>

      {billingCreationWarning && (
        <PageSection hasBodyWrapper={false}>
          <TenantBillingCreationWarning warning={billingCreationWarning} tenantId={tenant.id} />
        </PageSection>
      )}

      <PageSection hasBodyWrapper={false}>
        <Grid hasGutter>
          <GridItem md={6}>
            <section aria-labelledby="tenant-overview-title">
              <Stack hasGutter>
                <StackItem>
                  <Title headingLevel="h2" id="tenant-overview-title">
                    {t('Overview')}
                  </Title>
                </StackItem>
                <StackItem>
                  <DescriptionList isCompact aria-label={t('Tenant details')}>
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Domains')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        {tenant.spec?.domains?.length ? (
                          <List isPlain>
                            {tenant.spec.domains.map((domain, index) => (
                              <ListItem key={`${domain}-${index}`}>{domain}</ListItem>
                            ))}
                          </List>
                        ) : (
                          displayValue()
                        )}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                    <TenantBillingDescription tenant={tenant} billing={billing} />
                    {showsFreeTextBillingId(tenant.id, billing) && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('External billing ID')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          {displayValue(tenant.spec?.externalBillingId)}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Breakglass credentials')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        {tenant.spec?.breakGlassCredentialsSecret?.id ? (
                          <Link to={tenantBreakglassCredentialsPath(tenant.id)}>
                            {t('Credentials')}
                          </Link>
                        ) : (
                          displayValue()
                        )}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Registered')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        <Timestamp value={tenant.metadata?.creationTimestamp} />
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  </DescriptionList>
                </StackItem>
              </Stack>
            </section>
          </GridItem>
          <GridItem md={6}>
            <TenantSetup tenantId={tenant.id} steps={setupSteps} billing={billing} />
          </GridItem>
        </Grid>
      </PageSection>
    </>
  );
};

export default TenantDetailsPageContent;
