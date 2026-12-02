import {
  Alert,
  Button,
  Content,
  Split,
  SplitItem,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import { type AddOnOperator, AddOnOperators, type ClusterCatalogItem } from '@osac/types';

import { cel } from '../../api/cel';
import { useListAllResources } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { operatorDisplayName, resolveOperatorReference } from '../AddOnOperator/operatorSelection';
import CatalogFieldEditabilityLabel from '../catalog/CatalogFieldEditabilityLabel';
import { catalogFieldPolicyBehavior } from '../catalog/catalogFieldPolicyDisplay';

interface CatalogAddOnOperatorSummaryProps {
  item: ClusterCatalogItem;
  showHeading?: boolean;
  resolveMetadata?: boolean;
}

const CatalogAddOnOperatorSummary = ({
  item,
  showHeading = false,
  resolveMetadata = false,
}: CatalogAddOnOperatorSummaryProps) => {
  const { t } = useTranslation();
  const policy = item.fields?.addOnOperators;
  const references =
    policy?.behavior.case === 'locked'
      ? policy.behavior.value.items
      : policy?.behavior.case === 'editable'
        ? (policy.behavior.value.defaultValue?.items ?? [])
        : [];
  const ids = references.map((reference) => reference.id).filter(Boolean);
  const filter = ids.length
    ? cel<AddOnOperator>((builder) => builder.field('id').isIn(ids))
    : undefined;
  const { data, isPending, error, refetch } = useListAllResources(AddOnOperators, filter, {
    enabled: resolveMetadata && ids.length > 0,
  });
  const operators = data?.items ?? [];
  const editabilityLabel = (
    <CatalogFieldEditabilityLabel behavior={catalogFieldPolicyBehavior(policy) ?? 'editable'} />
  );

  return (
    <Stack hasGutter>
      <StackItem>
        {showHeading ? (
          <Split hasGutter>
            <SplitItem isFilled>
              <Title headingLevel="h3" size="md">
                {t('Add-on operators')}
              </Title>
            </SplitItem>
            <SplitItem>{editabilityLabel}</SplitItem>
          </Split>
        ) : (
          editabilityLabel
        )}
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
      {resolveMetadata && ids.length && isPending && !error ? (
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
