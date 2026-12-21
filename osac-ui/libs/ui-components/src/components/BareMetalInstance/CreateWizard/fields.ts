import {
  type Architecture,
  type BareMetalInstanceCatalogItem,
  BareMetalInstanceSecureBootIntention,
  type GuestOSFamily,
} from '@osac/types';

import {
  bareMetalDiskImageReferenceFromPolicy,
  bareMetalInstanceTypeReferenceFromPolicy,
} from '../../catalog/bareMetalCatalogItemResourceDisplay';
import { catalogFieldPolicyLocked } from '../../catalog/catalogFieldPolicyDisplay';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';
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

export const BM_SSH_KEY_FORM_PATH = 'spec.sshKey';

export const BM_USER_DATA_FORM_PATH = 'spec.userData';

export const BM_INSTANCE_TYPE_FORM_PATH = 'spec.instanceType';

export const BM_DISK_IMAGE_FORM_PATH = 'spec.diskImage';

export interface BareMetalInstanceWizardValues {
  catalogItemReference: { name: string; id: string };
  // Used for validation only, not sent on create/update.
  instanceTypeArchitecture: string;
  // Used for validation only, not sent on create/update.
  diskImageArchitectures: Architecture[];
  metadata: {
    name: string;
    project: string;
  };
  spec: {
    sshKey: ProvisioningFieldValue<string>;
    guestOsFamily: GuestOSFamily | undefined;
    userData: UserDataSourceFormField;
    instanceType: ProvisioningFieldValue<ResourceSelectValue>;
    diskImage: ProvisioningFieldValue<ResourceSelectValue>;
    networkAttachment: ProvisioningFieldValue<NetworkAttachmentFormFields>;
    autoExternalIpAttachment: ProvisioningFieldValue<boolean>;
    secureBoot: BareMetalInstanceSecureBootIntention;
  };
}

export const getBareMetalNetworkAttachment = (catalogItem?: BareMetalInstanceCatalogItem) => {
  if (!catalogItem) {
    return networkAttachmentFieldsFromPolicy(undefined);
  }
  return networkAttachmentFieldsFromPolicy(catalogItem.fields?.networkAttachments);
};

export const createEmptyBareMetalInstanceValues = (): BareMetalInstanceWizardValues => ({
  catalogItemReference: { name: '', id: '' },
  instanceTypeArchitecture: '',
  diskImageArchitectures: [],
  metadata: { name: '', project: '' },
  spec: {
    sshKey: provisioningFieldValue(''),
    guestOsFamily: undefined,
    userData: provisioningFieldValue({ source: 'inline', inline: '', secret: '' }),
    instanceType: provisioningFieldValue(emptyResourceSelectValue()),
    diskImage: provisioningFieldValue(emptyResourceSelectValue()),
    networkAttachment: provisioningFieldValue(getEmptyNetworkAttachmentFormFields()),
    autoExternalIpAttachment: provisioningFieldValue(false),
    secureBoot: BareMetalInstanceSecureBootIntention.PREFERRED,
  },
});

const diskImageSelectValueFromCatalog = (
  catalogItem: BareMetalInstanceCatalogItem,
): ResourceSelectValue => {
  const reference = bareMetalDiskImageReferenceFromPolicy(catalogItem.fields?.diskImage);
  if (!reference?.id && !reference?.name) {
    return emptyResourceSelectValue();
  }
  return { id: reference.id, name: reference.name };
};

const instanceTypeSelectValueFromCatalog = (
  catalogItem: BareMetalInstanceCatalogItem,
): ResourceSelectValue => {
  const reference = bareMetalInstanceTypeReferenceFromPolicy(catalogItem.fields?.instanceType);
  if (!reference?.id && !reference?.name) {
    return emptyResourceSelectValue();
  }
  return { id: reference.id ?? '', name: reference.name ?? '' };
};

export const getBareMetalInstanceInitialValues = (
  catalogItem?: BareMetalInstanceCatalogItem,
): BareMetalInstanceWizardValues => {
  const values = createEmptyBareMetalInstanceValues();
  if (!catalogItem) {
    return values;
  }

  return {
    ...values,
    catalogItemReference: {
      name: catalogItem.metadata?.name || '',
      id: catalogItem.id,
    },
    spec: {
      ...values.spec,
      sshKey: (() => {
        const field = getFieldFromCatalogItemPolicy<{ name: string }>(catalogItem.fields?.sshKey, {
          name: '',
        });
        return provisioningFieldValue(field.value.name ?? '', field.locked);
      })(),
      userData: getUserDataSourceFieldsFromPolicy(catalogItem.fields?.userDataSource),
      instanceType: provisioningFieldValue(
        instanceTypeSelectValueFromCatalog(catalogItem),
        catalogFieldPolicyLocked(catalogItem.fields?.instanceType),
      ),
      diskImage: provisioningFieldValue(
        diskImageSelectValueFromCatalog(catalogItem),
        catalogFieldPolicyLocked(catalogItem.fields?.diskImage),
      ),
      networkAttachment: getBareMetalNetworkAttachment(catalogItem),
      autoExternalIpAttachment: getFieldFromCatalogItemPolicy(
        catalogItem.fields?.autoExternalIpAttachment,
        false,
      ),
    },
  };
};
