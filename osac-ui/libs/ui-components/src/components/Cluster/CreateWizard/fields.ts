import type { ClusterCatalogItem, ClusterNodeSetMapPolicy } from '@osac/types';

import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';
import {
  type NetworkAttachmentFormFields,
  getEmptyNetworkAttachmentFormFields,
  networkAttachmentFieldsFromPolicy,
} from '../../ProvisioningWizard/fields/networkAttachments';
import {
  type ProvisioningFieldValue,
  getFieldFromCatalogItemPolicy,
  provisioningFieldValue,
} from '../../ProvisioningWizard/fields/provisioningFieldValue';

export interface ClusterNodeSetRow {
  rowId: string;
  name: string;
  hostType: ResourceSelectValue;
  size: number | undefined;
}

export interface ClusterWizardValues {
  catalogItemReference: { name: string; id: string };
  metadata: {
    name: string;
    project: string;
  };
  spec: {
    sshKey: ProvisioningFieldValue<string>;
    pullSecretSecret: ProvisioningFieldValue<string>;
    /** Selected ClusterVersion metadata.name (e.g. "4-17-0"); wrapped into spec.version at payload build. */
    versionName: ProvisioningFieldValue<string>;
    nodeSetRows: ProvisioningFieldValue<ClusterNodeSetRow[]>;
    network: {
      podCidr: ProvisioningFieldValue<string>;
      serviceCidr: ProvisioningFieldValue<string>;
    };
    networkAttachment: ProvisioningFieldValue<NetworkAttachmentFormFields>;
    autoExternalIpAttachment: ProvisioningFieldValue<boolean>;
  };
}

export const CLUSTER_SSH_KEY_FORM_PATH = 'spec.sshKey';
export const CLUSTER_PULL_SECRET_FORM_PATH = 'spec.pullSecretSecret';

const createNodeSetRowId = (): string => crypto.randomUUID();

export const createEmptyNodeSetRow = (): ClusterNodeSetRow => ({
  rowId: createNodeSetRowId(),
  name: '',
  hostType: emptyResourceSelectValue(),
  size: undefined,
});

export const createEmptyClusterValues = (): ClusterWizardValues => ({
  catalogItemReference: { name: '', id: '' },
  metadata: { name: '', project: '' },
  spec: {
    sshKey: provisioningFieldValue(''),
    pullSecretSecret: provisioningFieldValue(''),
    versionName: provisioningFieldValue(''),
    nodeSetRows: provisioningFieldValue([createEmptyNodeSetRow()]),
    network: {
      podCidr: provisioningFieldValue(''),
      serviceCidr: provisioningFieldValue(''),
    },
    networkAttachment: provisioningFieldValue(getEmptyNetworkAttachmentFormFields()),
    autoExternalIpAttachment: provisioningFieldValue(false),
  },
});

export const getInitialFormValues = (catalogItem?: ClusterCatalogItem): ClusterWizardValues => {
  const values = createEmptyClusterValues();
  if (!catalogItem) {
    return values;
  }
  const fields = catalogItem.fields;
  const networkAttachment = networkAttachmentFieldsFromPolicy(fields?.networkAttachment);
  return {
    ...values,
    catalogItemReference: {
      name: catalogItem.metadata?.name ?? '',
      id: catalogItem.id,
    },

    spec: {
      ...values.spec,
      sshKey: (() => {
        const field = getFieldFromCatalogItemPolicy<{ name: string }>(fields?.sshKey, { name: '' });
        return provisioningFieldValue(field.value.name ?? '', field.locked);
      })(),
      pullSecretSecret: (() => {
        const field = getFieldFromCatalogItemPolicy<{ name: string }>(fields?.pullSecretSecret, {
          name: '',
        });
        return provisioningFieldValue(field.value.name ?? '', field.locked);
      })(),
      versionName: (() => {
        const field = getFieldFromCatalogItemPolicy<{ name: string }>(fields?.version, {
          name: '',
        });
        return provisioningFieldValue(field.value.name ?? '', field.locked);
      })(),
      nodeSetRows: nodeSetRowsFromPolicy(fields?.nodeSets),
      network: {
        podCidr: getFieldFromCatalogItemPolicy(fields?.network?.podCidr, ''),
        serviceCidr: getFieldFromCatalogItemPolicy(fields?.network?.serviceCidr, ''),
      },
      networkAttachment,
      autoExternalIpAttachment: getFieldFromCatalogItemPolicy(
        fields?.autoExternalIpAttachment,
        false,
      ),
    },
  };
};

const nodeSetRowsFromPolicy = (
  policy: ClusterNodeSetMapPolicy | undefined,
): ProvisioningFieldValue<ClusterNodeSetRow[]> => {
  const behavior = policy?.behavior;
  const items =
    behavior?.case === 'locked'
      ? behavior.value.items
      : behavior?.case === 'editable'
        ? behavior.value.defaultValue?.items
        : undefined;
  const rows = Object.entries(items ?? {}).map(([name, nodeSet]) => ({
    rowId: createNodeSetRowId(),
    name,
    hostType: nodeSet.worker.value?.instanceType ?? emptyResourceSelectValue(),
    size: nodeSet.size,
  }));

  return provisioningFieldValue(
    rows.length > 0 ? rows : [createEmptyNodeSetRow()],
    behavior?.case === 'locked',
  );
};
