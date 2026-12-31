import { useParams } from 'react-router-dom';
import {
  Divider,
  Flex,
  FlexItem,
  PageSection,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { AddOnOperators as PrivateAddOnOperators } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { ResourceDetailHeader } from '@osac/ui-components/components/Resource/ResourceDetailHeader';
import ResourceDetailsPage from '@osac/ui-components/components/Resource/ResourceDetailsPage';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorClusterHealth from './AddOnOperatorClusterHealth';
import AddOnOperatorDetails from './AddOnOperatorDetails';
import AddOnOperatorPublicationAction from './AddOnOperatorPublicationAction';

const LIST_ROUTE = '/admin/infrastructure/add-on-operators';

const AddOnOperatorDetailsPage = () => {
  const { t } = useTranslation();
  const { operatorId = '' } = useParams<{ operatorId: string }>();
  const { allowed } = usePermissions(PrivateAddOnOperators, 'get');
  const { data, isLoading, error, refetch } = useGetResource(
    PrivateAddOnOperators,
    { id: operatorId },
    { enabled: allowed && Boolean(operatorId) },
  );
  const operator = data?.object;
  const name = operator?.title || t('Add-on operator');

  if (!allowed) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  return (
    <ResourceDetailsPage
      isLoading={isLoading}
      error={error}
      found={Boolean(operator)}
      refetch={refetch}
      parentTo={LIST_ROUTE}
      parentLabel={t('Add-on operators')}
      resourceLabel={t('add-on operator')}
    >
      {operator && (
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
                      parents={[{ to: LIST_ROUTE, label: t('Add-on operators') }]}
                      resourceName={name}
                      description={operator.description}
                    />
                  </FlexItem>
                  <FlexItem>
                    <AddOnOperatorPublicationAction operator={operator} variant="button" />
                  </FlexItem>
                </Flex>
              </StackItem>
              <StackItem>
                <Divider />
              </StackItem>
            </Stack>
          </PageSection>
          <PageSection hasBodyWrapper={false}>
            <Tabs key={operator.id} defaultActiveKey="details" mountOnEnter unmountOnExit>
              <Tab eventKey="details" title={<TabTitleText>{t('Details')}</TabTitleText>}>
                <AddOnOperatorDetails operator={operator} />
              </Tab>
              <Tab
                eventKey="cluster-health"
                title={<TabTitleText>{t('Cluster health')}</TabTitleText>}
              >
                <div className="pf-v6-u-mt-md">
                  <AddOnOperatorClusterHealth operator={operator} />
                </div>
              </Tab>
            </Tabs>
          </PageSection>
        </>
      )}
    </ResourceDetailsPage>
  );
};

export default AddOnOperatorDetailsPage;
