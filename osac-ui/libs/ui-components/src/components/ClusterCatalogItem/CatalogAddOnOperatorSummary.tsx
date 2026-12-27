import {
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { type ClusterCatalogItem } from '@osac/types';

import { useTranslation } from '../../hooks/useTranslation';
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
  const editabilityLabel = (
    <CatalogFieldEditabilityLabel behavior={catalogFieldPolicyBehavior(policy) ?? 'editable'} />
  );
  const operatorNames = references.length ? (
    <ul>
      {references.map((reference) => (
        <li key={reference.id || reference.name}>{reference.name || reference.id}</li>
      ))}
    </ul>
  ) : (
    <Content component="p">{t('No operators configured')}</Content>
  );

  return (
    <Stack hasGutter>
      {showHeading ? (
        <StackItem>
          <DescriptionList isCompact>
            <DescriptionListGroup>
              <DescriptionListTerm>{t('Add-on operators')}</DescriptionListTerm>
              <DescriptionListDescription>
                <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
                  <FlexItem>{operatorNames}</FlexItem>
                  <FlexItem>{editabilityLabel}</FlexItem>
                </Flex>
              </DescriptionListDescription>
            </DescriptionListGroup>
          </DescriptionList>
        </StackItem>
      ) : (
        <>
          <StackItem>{editabilityLabel}</StackItem>
          <StackItem>{operatorNames}</StackItem>
        </>
      )}
    </Stack>
  );
};

export default CatalogAddOnOperatorSummary;
