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

import { TENANTS_LIST_PATH } from '../routes';
import TenantBillingCard from './TenantBillingCard';
import TenantBillingCreationWarning, {
  type TenantBillingCreationWarningData,
} from './TenantBillingCreationWarning';
import TenantDetailsActionButtons from './TenantDetailsActionButtons';
import TenantSetup from './TenantSetup';
import { useTranslation } from '../../../hooks/useTranslation';
import { displayValue } from '../../../utils/detailFormatters';
import { Timestamp } from '../../Primitives/Timestamp';
import { ResourceDetailHeader } from '../../Resource/ResourceDetailHeader';
import { ResourceStatusLabel } from '../../Resource/ResourceStatusLabel';
import { showsFreeTextBillingId } from '../tenantBilling';
import {
  type TenantSetupStatus,
  getTenantSetupStatus,
  getTenantSetupSteps,
} from '../tenantSetupSteps';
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
  const setupStatus = getTenantSetupStatus(setupSteps, billing);
  const setupStatusLabels: Record<
    TenantSetupStatus,
    { status: 'ready' | 'progressing' | 'unspecified'; text: string }
  > = {
    ready: { status: 'ready', text: t('Ready for provisioning') },
    'needs-billing': { status: 'progressing', text: t('Needs billing setup') },
    'needs-identity-provider': {
      status: 'progressing',
      text: t('Needs identity provider'),
    },
    loading: { status: 'unspecified', text: t('Checking setup status…') },
    unavailable: { status: 'unspecified', text: t('Billing status unavailable') },
  };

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
                  titleAddon={
                    <TenantStatusLabel
                      tenantId={tenant.id}
                      state={tenant.status?.state}
                      billing={billing}
                      deleting={Boolean(tenant.metadata?.deletionTimestamp)}
                    />
                  }
                />
              </FlexItem>
              <FlexItem>
                <TenantDetailsActionButtons tenant={tenant} />
              </FlexItem>
            </Flex>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
        </Stack>
      </PageSection>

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
                {billingCreationWarning && (
                  <StackItem>
                    <TenantBillingCreationWarning warning={billingCreationWarning} />
                  </StackItem>
                )}
                <StackItem>
                  <DescriptionList isCompact aria-label={t('Tenant details')}>
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Setup status')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        <ResourceStatusLabel {...setupStatusLabels[setupStatus]} />
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        <TenantStatusLabel
                          tenantId={tenant.id}
                          state={tenant.status?.state}
                          billing={billing}
                          deleting={Boolean(tenant.metadata?.deletionTimestamp)}
                        />
                      </DescriptionListDescription>
                    </DescriptionListGroup>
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
                    {showsFreeTextBillingId(tenant.id, billing) && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>{t('External billing ID')}</DescriptionListTerm>
                        <DescriptionListDescription>
                          {displayValue(tenant.spec?.externalBillingId)}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    <DescriptionListGroup>
                      <DescriptionListTerm>{t('Registered')}</DescriptionListTerm>
                      <DescriptionListDescription>
                        <Timestamp value={tenant.metadata?.creationTimestamp} />
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  </DescriptionList>
                </StackItem>
                {billing.configured && (
                  <StackItem>
                    <TenantBillingCard tenant={tenant} billing={billing} />
                  </StackItem>
                )}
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
