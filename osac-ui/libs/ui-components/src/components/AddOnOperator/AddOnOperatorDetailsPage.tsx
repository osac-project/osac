import { useNavigate, useParams } from 'react-router-dom';
import {
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Label,
} from '@patternfly/react-core';

import { AddOnOperators as PrivateAddOnOperators } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ResourceDetailsPage from '@osac/ui-components/components/Resource/ResourceDetailsPage';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorPublicationAction from './AddOnOperatorPublicationAction';

const LIST_ROUTE = '/admin/infrastructure/add-on-operators';

const AddOnOperatorDetailsPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { operatorId = '' } = useParams<{ operatorId: string }>();
  const { allowed } = usePermissions(PrivateAddOnOperators, 'get');
  const { data, isLoading, error, refetch } = useGetResource(
    PrivateAddOnOperators,
    { id: operatorId },
    { enabled: allowed && Boolean(operatorId) },
  );
  const operator = data?.object;
  const name = operator?.title || operatorId;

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
        <ListPage
          title={name}
          description={operator.description}
          actions={<AddOnOperatorPublicationAction operator={operator} variant="button" />}
          breadcrumb={
            <Breadcrumb>
              <BreadcrumbItem>
                <Button variant="link" isInline onClick={() => navigate(LIST_ROUTE)}>
                  {t('Add-on operators')}
                </Button>
              </BreadcrumbItem>
              <BreadcrumbItem isActive>{name}</BreadcrumbItem>
            </Breadcrumb>
          }
        >
          <Card>
            <CardTitle>{t('Details')}</CardTitle>
            <CardBody>
              <DescriptionList isCompact columnModifier={{ default: '2Col' }}>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
                  <DescriptionListDescription>{name}</DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('ID')}</DescriptionListTerm>
                  <DescriptionListDescription>{operator.id}</DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Publication')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Label color={operator.published ? 'green' : 'grey'}>
                      {operator.published ? t('Published') : t('Unpublished')}
                    </Label>
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Minimum OpenShift version')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {operator.minOcpVersion || '—'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Maximum OpenShift version')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {operator.maxOcpVersion || '—'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Dependencies')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {operator.dependencies.map((dependency) => dependency.name).join(', ') || '—'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Exclusions')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    {operator.exclusions.map((exclusion) => exclusion.name).join(', ') || '—'}
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            </CardBody>
          </Card>
        </ListPage>
      )}
    </ResourceDetailsPage>
  );
};

export default AddOnOperatorDetailsPage;
