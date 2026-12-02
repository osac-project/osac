import type { ReactNode } from 'react';
import {
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Split,
  SplitItem,
} from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import CatalogFieldEditabilityLabel from '../../catalog/CatalogFieldEditabilityLabel';
import {
  type FieldPolicyLike,
  catalogFieldPolicyBehavior,
} from '../../catalog/catalogFieldPolicyDisplay';

interface CatalogConfigurationRowProps {
  label: string;
  value: ReactNode;
  policy: FieldPolicyLike;
  policyLabelInTerm?: boolean;
}

export const CatalogConfigurationRow = ({
  label,
  value,
  policy,
  policyLabelInTerm = false,
}: CatalogConfigurationRowProps) => {
  const { t } = useTranslation();
  const behavior = catalogFieldPolicyBehavior(policy);

  if (!behavior) {
    return null;
  }

  return (
    <DescriptionListGroup>
      <DescriptionListTerm>
        {policyLabelInTerm ? (
          <Split hasGutter>
            <SplitItem isFilled>{label}</SplitItem>
            <SplitItem>
              <CatalogFieldEditabilityLabel behavior={behavior} />
            </SplitItem>
          </Split>
        ) : (
          label
        )}
      </DescriptionListTerm>
      <DescriptionListDescription>
        {policyLabelInTerm ? (
          (value ?? t('Not set'))
        ) : (
          <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
            <FlexItem>{value ?? t('Not set')}</FlexItem>
            <FlexItem>
              <CatalogFieldEditabilityLabel behavior={behavior} />
            </FlexItem>
          </Flex>
        )}
      </DescriptionListDescription>
    </DescriptionListGroup>
  );
};
