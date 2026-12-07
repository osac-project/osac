import { create } from '@bufbuild/protobuf';

import {
  StorageTierReferenceSchema,
  type ComputeInstanceCatalogItem,
  type GuestOSFamily,
} from '@osac/types';

import { type ResourceSelectValue, emptyResourceSelectValue } from '../../Form/resourceSelectValue';
import {
  type NetworkAttachmentFormFields,
  getEmptyNetworkAttachmentFormFields,
  networkAttachmentFieldsFromPolicy,
} from '../../ProvisioningWizard/fields/networkAttachments';
import type {
  ProvisioningFieldValue,
  UserDataSourceFormField,
} from '../../ProvisioningWizard/fields/provisioningFieldValue';
import {
  getFieldFromCatalogItemPolicy,
  getUserDataSourceFieldsFromPolicy,
  provisioningFieldValue,
} from '../../ProvisioningWizard/fields/provisioningFieldValue';

export interface ComputeInstanceNetworkingValues {
  networkAttachment: ProvisioningFieldValue<NetworkAttachmentFormFields>;
  autoExternalIpAttachment: ProvisioningFieldValue<boolean>;
}

export interface ComputeInstanceDiskValues {
  sizeGib: number | undefined;
  storageTier: ResourceSelectValue;
}

interface ComputeInstanceDiskListPolicyValue {
  items: Array<{
    sizeGib?: number;
    storageTier?: ResourceSelectValue;
  }>;
}

export interface ComputeInstanceWizardValues {
  catalogItemReference: { name: string; id: string; tenant?: string };
  metadata: {
    name: string;
    project: string;
  };
  spec: {
    sshKey: ProvisioningFieldValue<string>;
    sshKeyTenant?: string;
    guestOsFamily: GuestOSFamily | undefined;
    diskImage: ProvisioningFieldValue<ResourceSelectValue>;
    instanceType: ProvisioningFieldValue<ResourceSelectValue>;
    userData: UserDataSourceFormField;
    bootDisk: {
      sizeGib: ProvisioningFieldValue<number | undefined>;
      storageTier: ProvisioningFieldValue<ResourceSelectValue>;
    };
    additionalDisks: ProvisioningFieldValue<ComputeInstanceDiskValues[]>;
    networking: ComputeInstanceNetworkingValues;
  };
}

export const createEmptyComputeInstanceValues = (): ComputeInstanceWizardValues => ({
  catalogItemReference: { name: '', id: '', tenant: '' },
  metadata: { name: '', project: '' },
  spec: {
    sshKey: provisioningFieldValue(''),
    sshKeyTenant: '',
    guestOsFamily: undefined,
    diskImage: provisioningFieldValue(emptyResourceSelectValue()),
    instanceType: provisioningFieldValue(emptyResourceSelectValue()),
    userData: provisioningFieldValue({ source: 'inline', inline: '', secret: '' }),
    bootDisk: {
      sizeGib: provisioningFieldValue(undefined),
      storageTier: provisioningFieldValue(emptyResourceSelectValue()),
    },
    additionalDisks: provisioningFieldValue([]),
    networking: {
      networkAttachment: provisioningFieldValue(getEmptyNetworkAttachmentFormFields()),
      autoExternalIpAttachment: provisioningFieldValue(false),
    },
  },
});

export const VM_SSH_KEY_FORM_PATH = 'spec.sshKey';
export const VM_DISK_IMAGE_FORM_PATH = 'spec.diskImage';
export const VM_USER_DATA_FORM_PATH = 'spec.userData';

export const getComputeInstanceNetworkAttachment = (
  catalogItem?: ComputeInstanceCatalogItem,
): ProvisioningFieldValue<NetworkAttachmentFormFields> => {
  if (!catalogItem) {
    return provisioningFieldValue(getEmptyNetworkAttachmentFormFields());
  }

  return networkAttachmentFieldsFromPolicy(catalogItem.fields?.networkAttachments);
};

export const getComputeInstanceInitialValues = (
  catalogItem?: ComputeInstanceCatalogItem,
): ComputeInstanceWizardValues => {
  const values = createEmptyComputeInstanceValues();
  if (!catalogItem) {
    return values;
  }
  const sshKeyField = getFieldFromCatalogItemPolicy<{ name: string; tenant?: string }>(
    catalogItem.fields?.sshKey,
    { name: '' },
  );
  return {
    ...values,
    catalogItemReference: {
      name: catalogItem.metadata?.name || '',
      id: catalogItem.id,
      tenant: catalogItem.metadata?.tenant ?? '',
    },
    spec: {
      ...values.spec,
      userData: getUserDataSourceFieldsFromPolicy(catalogItem.fields?.userDataSource),
      sshKey: provisioningFieldValue(sshKeyField.value.name ?? '', sshKeyField.locked),
      sshKeyTenant: sshKeyField.value.tenant ?? '',
      diskImage: getFieldFromCatalogItemPolicy(
        catalogItem.fields?.diskImage,
        emptyResourceSelectValue(),
      ),
      instanceType: (() => {
        const field = getFieldFromCatalogItemPolicy<ResourceSelectValue>(
          catalogItem.fields?.instanceType,
          emptyResourceSelectValue(),
        );
        return provisioningFieldValue(
          {
            id: field.value.id || '',
            name: field.value.name || '',
            ...(field.value.tenant ? { tenant: field.value.tenant } : {}),
          },
          field.locked,
        );
      })(),
      bootDisk: {
        sizeGib: getFieldFromCatalogItemPolicy(catalogItem.fields?.bootDisk?.sizeGib, undefined),
        storageTier: getFieldFromCatalogItemPolicy(
          catalogItem.fields?.bootDisk?.storageTier,
          create(StorageTierReferenceSchema),
        ),
      },
      additionalDisks: (() => {
        const field = getFieldFromCatalogItemPolicy<ComputeInstanceDiskListPolicyValue>(
          catalogItem.fields?.additionalDisks,
          { items: [] },
        );
        return provisioningFieldValue(
          field.value.items.map((entry) => ({
            sizeGib: entry.sizeGib,
            storageTier: entry.storageTier
              ? { id: entry.storageTier.id, name: entry.storageTier.name }
              : emptyResourceSelectValue(),
          })),
          field.locked,
        );
      })(),
      networking: {
        networkAttachment: getComputeInstanceNetworkAttachment(catalogItem),
        autoExternalIpAttachment: getFieldFromCatalogItemPolicy(
          catalogItem.fields?.autoExternalIpAttachment,
          false,
        ),
      },
    },
  };
};
