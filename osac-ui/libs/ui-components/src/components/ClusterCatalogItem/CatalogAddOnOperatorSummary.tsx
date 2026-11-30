import { Alert, Button, Content, Stack, StackItem, Title } from '@patternfly/react-core';

import { AddOnOperators, type ClusterCatalogItem } from '@osac/types';

import { useListAllResources } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { operatorDisplayName, resolveOperatorReference } from '../AddOnOperator/operatorSelection';
import CatalogFieldEditabilityLabel from '../catalog/CatalogFieldEditabilityLabel';
import { catalogFieldPolicyBehavior } from '../catalog/catalogFieldPolicyDisplay';

interface CatalogAddOnOperatorSummaryProps {
  item: ClusterCatalogItem;
  showHeading?: boolean;
}

const CatalogAddOnOperatorSummary = ({
  item,
  showHeading = false,
}: CatalogAddOnOperatorSummaryProps) => {
  const { t } = useTranslation();
  const policy = item.fields?.addOnOperators;
  const references =
    policy?.behavior.case === 'locked'
      ? policy.behavior.value.items
      : policy?.behavior.case === 'editable'
        ? (policy.behavior.value.defaultValue?.items ?? [])
        : [];
  const { data, isPending, error, refetch } = useListAllResources(AddOnOperators, undefined, {
    enabled: references.length > 0,
  });
  const operators = data?.items ?? [];

  return (
    <Stack hasGutter>
      {showHeading ? (
        <StackItem>
          <Title headingLevel="h3" size="md">
            {t('Add-on operators')}
          </Title>
        </StackItem>
      ) : null}
      <StackItem>
        <CatalogFieldEditabilityLabel behavior={catalogFieldPolicyBehavior(policy) ?? 'editable'} />
      </StackItem>
      <StackItem>
        {references.length ? (
          <ul>
            {references.map((reference) => {
              const operator = resolveOperatorReference(operators, reference);
              return (
                <li key={reference.id || reference.name}>
                  {operator ? operatorDisplayName(operator) : reference.name || reference.id}
                </li>
              );
            })}
          </ul>
        ) : (
          <Content component="p">{t('No operators configured')}</Content>
        )}
      </StackItem>
      {references.length && isPending && !error ? (
        <StackItem role="status">{t('Loading operator details…')}</StackItem>
      ) : null}
      {error ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Could not load operator details')}>
            {getErrorMessage(error)}{' '}
            <Button variant="link" isInline onClick={() => void refetch()}>
              {t('Retry')}
            </Button>
          </Alert>
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default CatalogAddOnOperatorSummary;
