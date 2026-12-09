import type { MessageInitShape } from '@bufbuild/protobuf';

import {
  type ClusterCatalogItem,
  ClusterCatalogItemSchema,
  ClusterCatalogNodeSetSchema,
  ClusterNodeSetMapSchema,
} from '@osac/types';

import type { ClusterCatalogItemValues } from './values';
import { catalogGeneralItemPayload } from '../../CatalogItem/CatalogGeneralStep';
import { catalogFieldPolicyFromValue } from '../../CatalogItem/catalogItemPolicy';
import type { ClusterNodeSetRow } from '../../Cluster/CreateWizard/fields';
import { type ResourceSelectValue } from '../../Form/resourceSelectValue';

type CatalogItemFieldsInit = NonNullable<
  MessageInitShape<typeof ClusterCatalogItemSchema>['fields']
>;

const isEmptyString = (value: string) => !value.trim();
const isEmptyResource = (value: ResourceSelectValue) => !value.id;
const isEmptyNodeSetList = (value: ClusterNodeSetRow[]) => !value.length;

const toTrimmedString = (value: string) => value.trim();
const toVersionReference = (value: ResourceSelectValue) => ({
  id: value.id,
  name: value.name,
  ...(value.tenant ? { tenant: value.tenant } : {}),
});

const toNodeSetMap = (
  value: ClusterNodeSetRow[],
): MessageInitShape<typeof ClusterNodeSetMapSchema> => {
  const items: NonNullable<MessageInitShape<typeof ClusterNodeSetMapSchema>['items']> = {};

  for (const row of value) {
    const nodeSet: MessageInitShape<typeof ClusterCatalogNodeSetSchema> = {
      ...(row.size !== undefined ? { size: row.size } : {}),
      worker: {
        case: 'bareMetal',
        value: {
          instanceType: {
            id: row.hostType.id,
            name: row.hostType.name,
            tenant: 'shared',
          },
        },
      },
    };
    items[row.name] = nodeSet;
  }

  return { items: value.length > 0 ? items : undefined };
};

const buildClusterCatalogItemFieldsPayload = (
  values: ClusterCatalogItemValues,
  item?: ClusterCatalogItem,
): CatalogItemFieldsInit => {
  const fields: CatalogItemFieldsInit = {};

  const addOnOperators = catalogFieldPolicyFromValue(
    values.addOnOperators,
    (value) => value.length === 0,
    (value) => ({ items: value }),
  );
  if (addOnOperators) {
    fields.addOnOperators = addOnOperators;
  } else if (item?.fields?.addOnOperators) {
    fields.addOnOperators = undefined;
  }

  const version = catalogFieldPolicyFromValue(values.version, isEmptyResource, toVersionReference);
  if (version) {
    fields.version = version;
  } else if (item?.fields?.version) {
    fields.version = undefined;
  }

  const nodeSets = catalogFieldPolicyFromValue(values.nodeSets, isEmptyNodeSetList, toNodeSetMap);
  if (nodeSets) {
    fields.nodeSets = nodeSets;
  } else if (item?.fields?.nodeSets) {
    fields.nodeSets = undefined;
  }

  const podCidr = catalogFieldPolicyFromValue(values.podCidr, isEmptyString, toTrimmedString);
  const serviceCidr = catalogFieldPolicyFromValue(
    values.serviceCidr,
    isEmptyString,
    toTrimmedString,
  );
  if (podCidr || serviceCidr) {
    fields.network = {
      ...(podCidr ? { podCidr } : {}),
      ...(!podCidr && item?.fields?.network?.podCidr ? { podCidr: undefined } : {}),
      ...(serviceCidr ? { serviceCidr } : {}),
      ...(!serviceCidr && item?.fields?.network?.serviceCidr ? { serviceCidr: undefined } : {}),
    };
  } else if (item?.fields?.network) {
    fields.network = {
      podCidr: undefined,
      serviceCidr: undefined,
    };
  }

  return fields;
};

export const buildClusterCatalogItemCreatePayload = (
  values: ClusterCatalogItemValues,
): MessageInitShape<typeof ClusterCatalogItemSchema> => ({
  metadata: catalogGeneralItemPayload(values),
  description: values.description,
  template: values.template,
  published: false,
  fields: buildClusterCatalogItemFieldsPayload(values),
});

export const buildClusterCatalogItemUpdatePayload = (
  item: ClusterCatalogItem,
  values: ClusterCatalogItemValues,
): MessageInitShape<typeof ClusterCatalogItemSchema> => ({
  description: values.description,
  fields: buildClusterCatalogItemFieldsPayload(values, item),
});

export const buildClusterCatalogItemUpdateRequest = (
  item: ClusterCatalogItem,
  values: ClusterCatalogItemValues,
) => {
  const payload = buildClusterCatalogItemUpdatePayload(item, values);
  return { object: { id: item.id, ...payload } };
};
