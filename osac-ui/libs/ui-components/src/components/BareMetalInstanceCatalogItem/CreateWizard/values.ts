import {
  type Architecture,
  type BareMetalInstanceCatalogItem,
  type BareMetalInstanceType,
  type BareMetalInstanceTypeReference,
  type DiskImage,
  type DiskImageReference,
  type GuestOSFamily,
} from '@osac/types';

export interface BareMetalCatalogItemEditResources {
  instanceType?: BareMetalInstanceType;
  diskImage?: DiskImage;
}

import {
  type CatalogGeneralValues,
  catalogGeneralValues,
  catalogGeneralValuesFromItem,
} from '../../CatalogItem/CatalogGeneralStep';
import { catalogUserDataValuesFromPolicy } from '../../CatalogItem/catalogUserData';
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

export interface BareMetalCatalogItemValues extends CatalogGeneralValues {
  guestOsFamily: GuestOSFamily | undefined;
  instanceType: ProvisioningFieldValue<ResourceSelectValue>;
  diskImage: ProvisioningFieldValue<ResourceSelectValue>;
  userData: ProvisioningFieldValue<string>;
  userDataSecret: ProvisioningFieldValue<string>;
  // Used for validation only, not sent on create/update.
  instanceTypeArchitecture: string;
  // Used for validation only, not sent on create/update.
  diskImageArchitectures: Architecture[];
}

export const emptyBareMetalCatalogItemValues = (): BareMetalCatalogItemValues => ({
  ...catalogGeneralValues(),
  guestOsFamily: undefined,
  instanceType: provisioningFieldValue(emptyResourceSelectValue()),
  diskImage: provisioningFieldValue(emptyResourceSelectValue()),
  userData: provisioningFieldValue(''),
  userDataSecret: provisioningFieldValue(''),
  instanceTypeArchitecture: '',
  diskImageArchitectures: [],
});

export const getBareMetalCatalogItemInitialValues = (
  item?: BareMetalInstanceCatalogItem,
  editResources?: BareMetalCatalogItemEditResources,
): BareMetalCatalogItemValues => {
  if (!item) {
    return emptyBareMetalCatalogItemValues();
  }

  const fields = item.fields;
  const instanceType = getFieldFromCatalogItemPolicy<BareMetalInstanceTypeReference | undefined>(
    fields?.instanceType,
    undefined,
  );
  const diskImage = getFieldFromCatalogItemPolicy<DiskImageReference | undefined>(
    fields?.diskImage,
    undefined,
  );

  return {
    ...catalogGeneralValuesFromItem(item),
    guestOsFamily: undefined,
    instanceType: provisioningFieldValue(
      resourceSelectValueFromReference(instanceType.value),
      instanceType.locked,
    ),
    diskImage: provisioningFieldValue(
      resourceSelectValueFromReference(diskImage.value),
      diskImage.locked,
    ),
    ...catalogUserDataValuesFromPolicy(fields?.userDataSource),
    instanceTypeArchitecture: editResources?.instanceType?.spec?.hardware?.cpu?.architecture ?? '',
    diskImageArchitectures: editResources?.diskImage?.spec?.architecture ?? [],
  };
};
