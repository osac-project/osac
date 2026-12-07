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
  catalogItemReference: { name: string; id: string; tenant?: string };
  metadata: {
    name: string;
    project: string;
  };
  spec: {
    sshKey: ProvisioningFieldValue<string>;
    sshKeyTenant?: string;
    pullSecretSecret: ProvisioningFieldValue<string>;
    /** Selected ClusterVersion metadata.name (e.g. "4-17-0"); wrapped into spec.version at payload build. */
    versionName: ProvisioningFieldValue<string>;
    versionTenant?: string;
    nodeSetRows: ProvisioningFieldValue<ClusterNodeSetRow[]>;
    network: {
      podCidr: ProvisioningFieldValue<string>;
      serviceCidr: ProvisioningFieldValue<string>;
    };
    networkAttachment: ProvisioningFieldValue<NetworkAttachmentFormFields>;
    autoExternalIpAttachment: ProvisioningFieldValue<boolean>;
  };
}

export const CLUSTER_SSH_KEY_WIRE_PATH = 'ssh_key';
export const CLUSTER_SSH_KEY_FORM_PATH = 'spec.sshKey';
export const CLUSTER_PULL_SECRET_WIRE_PATH = 'pull_secret_secret.name';
export const CLUSTER_PULL_SECRET_FORM_PATH = 'spec.pullSecretSecret';
export const CLUSTER_VERSION_WIRE_PATH = 'version';
export const CLUSTER_POD_CIDR_WIRE_PATH = 'network.pod_cidr';
export const CLUSTER_SERVICE_CIDR_WIRE_PATH = 'network.service_cidr';

export const clusterSshKeyWirePath = CLUSTER_SSH_KEY_WIRE_PATH;

export const CLUSTER_CONFIGURATION_CATALOG_PATHS = [
  CLUSTER_VERSION_WIRE_PATH,
  'spec.version',
] as const;

export const CLUSTER_NETWORKING_CATALOG_PATHS = [
  CLUSTER_POD_CIDR_WIRE_PATH,
  'spec.network.pod_cidr',
  CLUSTER_SERVICE_CIDR_WIRE_PATH,
  'spec.network.service_cidr',
] as const;

export const createNodeSetRowId = (): string => crypto.randomUUID();

export const createEmptyNodeSetRow = (): ClusterNodeSetRow => ({
  rowId: createNodeSetRowId(),
  name: '',
  hostType: emptyResourceSelectValue(),
  size: undefined,
});

export const createEmptyClusterValues = (): ClusterWizardValues => ({
  catalogItemReference: { name: '', id: '', tenant: '' },
  metadata: { name: '', project: '' },
  spec: {
    sshKey: provisioningFieldValue(''),
    sshKeyTenant: '',
    pullSecretSecret: provisioningFieldValue(''),
    versionName: provisioningFieldValue(''),
    versionTenant: '',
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
  const sshKeyField = getFieldFromCatalogItemPolicy<{ name: string; tenant?: string }>(
    fields?.sshKey,
    { name: '' },
  );
  const versionField = getFieldFromCatalogItemPolicy<ResourceSelectValue>(
    fields?.version,
    emptyResourceSelectValue(),
  );
  return {
    ...values,
    catalogItemReference: {
      name: catalogItem.metadata?.name ?? '',
      id: catalogItem.id,
      tenant: catalogItem.metadata?.tenant ?? '',
    },

    spec: {
      ...values.spec,
      sshKey: provisioningFieldValue(sshKeyField.value.name ?? '', sshKeyField.locked),
      sshKeyTenant: sshKeyField.value.tenant ?? '',
      pullSecretSecret: (() => {
        const field = getFieldFromCatalogItemPolicy<{ name: string }>(fields?.pullSecretSecret, {
          name: '',
        });
        return provisioningFieldValue(field.value.name ?? '', field.locked);
      })(),
      versionName: provisioningFieldValue(versionField.value.name ?? '', versionField.locked),
      versionTenant: versionField.value.tenant ?? '',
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
