import type {
  AddOnOperatorReference,
  ClusterCatalogItem,
  ClusterNodeSetMap,
  ClusterVersionReference,
} from '@osac/types';

import type { OperatorReferenceValue } from '../../AddOnOperator/operatorSelection';
import {
  type CatalogGeneralValues,
  catalogGeneralValues,
  catalogGeneralValuesFromItem,
} from '../../CatalogItem/CatalogGeneralStep';
import { type ClusterNodeSetRow, createEmptyNodeSetRow } from '../../Cluster/CreateWizard/fields';
import {
  type ResourceSelectValue,
  emptyResourceSelectValue,
  resourceSelectValueFromReference,
} from '../../Form/resourceSelectValue';
import {
  type ProvisioningFieldValue,
  getFieldFromCatalogItemPolicy,
  provisioningFieldValue,
} from '../../ProvisioningWizard/fields/provisioningFieldValue';
export interface ClusterCatalogItemValues extends CatalogGeneralValues {
  addOnOperators: ProvisioningFieldValue<OperatorReferenceValue[]>;
  version: ProvisioningFieldValue<ResourceSelectValue>;
  nodeSets: ProvisioningFieldValue<ClusterNodeSetRow[]>;
  podCidr: ProvisioningFieldValue<string>;
  serviceCidr: ProvisioningFieldValue<string>;
}

export const emptyClusterCatalogItemValues = (): ClusterCatalogItemValues => ({
  ...catalogGeneralValues(),
  addOnOperators: provisioningFieldValue([]),
  version: provisioningFieldValue(emptyResourceSelectValue()),
  nodeSets: provisioningFieldValue([]),
  podCidr: provisioningFieldValue(''),
  serviceCidr: provisioningFieldValue(''),
});

export const getClusterCatalogItemInitialValues = (
  item?: ClusterCatalogItem,
): ClusterCatalogItemValues => {
  if (!item) {
    return emptyClusterCatalogItemValues();
  }

  const fields = item.fields;
  const nodeSetPolicy = fields?.nodeSets;
  const nodeSetItems = getFieldFromCatalogItemPolicy<ClusterNodeSetMap | undefined>(
    nodeSetPolicy,
    undefined,
  ).value?.items;
  const nodeSetRows = Object.entries(nodeSetItems ?? {}).map(([name, nodeSet]) => ({
    ...createEmptyNodeSetRow(),
    name,
    hostType: resourceSelectValueFromReference(
      nodeSet.worker.case === 'bareMetal' || nodeSet.worker.case === 'virtualMachine'
        ? nodeSet.worker.value.instanceType
        : undefined,
    ),
    size: nodeSet.size,
  }));
  const version = getFieldFromCatalogItemPolicy<ClusterVersionReference | undefined>(
    fields?.version,
    undefined,
  );
  const podCidr = getFieldFromCatalogItemPolicy<string | undefined>(
    fields?.network?.podCidr,
    undefined,
  );
  const serviceCidr = getFieldFromCatalogItemPolicy<string | undefined>(
    fields?.network?.serviceCidr,
    undefined,
  );
  const addOnOperators = getFieldFromCatalogItemPolicy<
    { items: AddOnOperatorReference[] } | undefined
  >(fields?.addOnOperators, undefined);

  return {
    ...catalogGeneralValuesFromItem(item),
    addOnOperators: provisioningFieldValue(
      (addOnOperators.value?.items ?? []).map(({ id, name, project, tenant }) => ({
        id,
        name,
        project,
        tenant,
      })),
      addOnOperators.locked,
    ),
    version: provisioningFieldValue(
      resourceSelectValueFromReference(version.value),
      version.locked,
    ),
    nodeSets: provisioningFieldValue(nodeSetRows, nodeSetPolicy?.behavior.case === 'locked'),
    podCidr: provisioningFieldValue(podCidr.value ?? '', podCidr.locked),
    serviceCidr: provisioningFieldValue(serviceCidr.value ?? '', serviceCidr.locked),
  };
};

export type { ClusterNodeSetRow };
