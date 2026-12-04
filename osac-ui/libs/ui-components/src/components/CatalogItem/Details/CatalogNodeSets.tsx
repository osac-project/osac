import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import type { ClusterNodeSetMapPolicy } from '@osac/types';

import { useTranslation } from '../../../hooks/useTranslation';
import CatalogFieldEditabilityLabel from '../../catalog/CatalogFieldEditabilityLabel';
import {
  type FieldPolicyLike,
  catalogFieldPolicyBehavior,
} from '../../catalog/catalogFieldPolicyDisplay';
import { clusterNodeSetItemsFromPolicy } from '../../catalog/clusterCatalogItemResourceDisplay';

import './CatalogNodeSets.css';

interface CatalogNodeSetsProps {
  policy: ClusterNodeSetMapPolicy | undefined;
}

const CatalogNodeSets = ({ policy }: CatalogNodeSetsProps) => {
  const { t } = useTranslation();
  const behavior = catalogFieldPolicyBehavior(policy as FieldPolicyLike);
  const nodeSets = clusterNodeSetItemsFromPolicy(policy);

  if (!behavior) {
    return null;
  }

  return (
    <DescriptionListGroup>
      <DescriptionListTerm>{t('Node sets')}</DescriptionListTerm>
      <DescriptionListDescription>
        <Stack hasGutter>
          <StackItem>
            <CatalogFieldEditabilityLabel behavior={behavior} />
          </StackItem>
          {nodeSets && Object.keys(nodeSets).length > 0 ? (
            <StackItem>
              <DescriptionList
                isCompact
                aria-label={t('Node sets')}
                className="catalog-node-sets__list"
              >
                {Object.entries(nodeSets).map(([name, nodeSet]) => {
                  const worker = nodeSet.worker;
                  const hostTypeLabel =
                    worker.case === 'bareMetal' || worker.case === 'virtualMachine'
                      ? worker.value.instanceType?.name
                      : undefined;

                  return (
                    <DescriptionListGroup key={name}>
                      <DescriptionListTerm>{name}</DescriptionListTerm>
                      <DescriptionListDescription>
                        {t(
                          nodeSet.size === 1
                            ? '{{hostType}} · {{size}} node'
                            : '{{hostType}} · {{size}} nodes',
                          {
                            hostType: hostTypeLabel,
                            size: nodeSet.size,
                          },
                        )}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                  );
                })}
              </DescriptionList>
            </StackItem>
          ) : (
            <StackItem>{t('Not set')}</StackItem>
          )}
        </Stack>
      </DescriptionListDescription>
    </DescriptionListGroup>
  );
};

export default CatalogNodeSets;
