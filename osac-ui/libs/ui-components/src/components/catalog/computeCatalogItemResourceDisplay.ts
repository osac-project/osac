import type {
  ComputeInstanceCatalogItem,
  ComputeInstanceCatalogItemFields,
  DiskImage,
  DiskImageReference,
  InstanceTypeReference,
} from '@osac/types';

import { bareMetalCatalogDiskImageLabel } from './bareMetalCatalogItemResourceDisplay';
import {
  catalogFieldPolicyIsConfigured,
  catalogResourceHasDisplayValue,
} from './catalogFieldPolicyDisplay';

type BootDiskSizePolicy = NonNullable<
  NonNullable<ComputeInstanceCatalogItemFields['bootDisk']>['sizeGib']
>;

type ComputeInstanceTypePolicy = NonNullable<ComputeInstanceCatalogItemFields['instanceType']>;
type ComputeDiskImagePolicy = NonNullable<ComputeInstanceCatalogItemFields['diskImage']>;

export const computeCatalogItemFields = (
  catalogItem: ComputeInstanceCatalogItem,
): ComputeInstanceCatalogItemFields | undefined => catalogItem.fields;

export const int32ValueFromPolicy = (
  policy: BootDiskSizePolicy | undefined,
): number | undefined => {
  if (policy?.behavior.case === 'locked') {
    return policy.behavior.value;
  }
  if (policy?.behavior.case === 'editable') {
    return policy.behavior.value.defaultValue;
  }
  return undefined;
};

export const computeInstanceTypeReferenceFromPolicy = (
  policy: ComputeInstanceTypePolicy | undefined,
): InstanceTypeReference | undefined => {
  if (policy?.behavior.case === 'locked') {
    return policy.behavior.value;
  }
  if (policy?.behavior.case === 'editable') {
    return policy.behavior.value.defaultValue;
  }
  return undefined;
};

export const computeDiskImageReferenceFromPolicy = (policy: ComputeDiskImagePolicy | undefined) => {
  if (policy?.behavior.case === 'locked') {
    return policy.behavior.value;
  }
  if (policy?.behavior.case === 'editable') {
    return policy.behavior.value.defaultValue;
  }
  return undefined;
};

export const formatComputeCatalogDiskImage = (
  fields: ComputeInstanceCatalogItemFields | undefined,
  diskImage: DiskImage | undefined,
  reference: DiskImageReference | undefined,
): string | undefined => {
  if (!catalogFieldPolicyIsConfigured(fields?.diskImage)) {
    return undefined;
  }
  const label = bareMetalCatalogDiskImageLabel(diskImage, reference);
  if (!catalogResourceHasDisplayValue(label)) {
    return undefined;
  }
  return label;
};
