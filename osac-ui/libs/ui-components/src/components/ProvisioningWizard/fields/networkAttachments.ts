import {
  type FieldPolicyLike,
  catalogFieldPolicyLocked,
} from '../../catalog/catalogFieldPolicyDisplay';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';

export interface NetworkAttachmentFormFields {
  useDefaultNetwork: boolean;
  virtualNetwork: ResourceSelectValue;
  subnet: ResourceSelectValue;
  securityGroups: ResourceSelectValue[];
}

export const getEmptyNetworkAttachmentFormFields = (): NetworkAttachmentFormFields => ({
  useDefaultNetwork: true,
  virtualNetwork: emptyResourceSelectValue(),
  subnet: emptyResourceSelectValue(),
  securityGroups: [],
});

interface ProjectChangeSetters {
  setFieldValue: (
    field: string,
    value: unknown,
    shouldValidate?: boolean,
  ) => void | Promise<unknown>;
  setFieldTouched: (
    field: string,
    touched?: boolean,
    shouldValidate?: boolean,
  ) => void | Promise<unknown>;
}

/**
 * Clears the project-scoped network attachment when the workload project
 * changes. The wizards call this from their General step, where the project
 * is selected — the pickers themselves live on the networking step, which is
 * only mounted while active and never sees the change. The tenant-default
 * choice stays; the scoped fields and their touched state reset, so the
 * required errors surface only on the next navigation attempt.
 * Catalog-locked attachments are left alone — the catalog owns them.
 */
export const clearNetworkAttachmentOnProjectChange = (
  name: string,
  isLocked: boolean,
  { setFieldValue, setFieldTouched }: ProjectChangeSetters,
) => {
  if (isLocked) {
    return;
  }
  void setFieldValue(`${name}.value.virtualNetwork`, emptyResourceSelectValue(), false);
  void setFieldValue(`${name}.value.subnet`, emptyResourceSelectValue(), false);
  void setFieldValue(`${name}.value.securityGroups`, [], false);
  void setFieldTouched(`${name}.value.virtualNetwork`, false, false);
  void setFieldTouched(`${name}.value.subnet`, false, false);
  void setFieldTouched(`${name}.value.securityGroups`, false, false);
};

interface CatalogResourceReference {
  id?: string;
  name?: string;
}

interface CatalogNetworkAttachment {
  virtualNetwork?: CatalogResourceReference;
  subnet?: CatalogResourceReference;
  securityGroups?: CatalogResourceReference[];
}

interface CatalogNetworkAttachmentList {
  items?: CatalogNetworkAttachment[];
}

const resourceSelectValueFromReference = (
  reference?: CatalogResourceReference,
): ResourceSelectValue => ({
  id: reference?.id?.trim() ?? '',
  name: reference?.name?.trim() ?? '',
});

const attachmentFromPolicy = (
  policy: FieldPolicyLike<unknown>,
): CatalogNetworkAttachment | undefined => {
  const policyValue =
    policy?.behavior?.case === 'locked'
      ? policy.behavior.value
      : policy?.behavior?.case === 'editable'
        ? (policy.behavior.value as { defaultValue?: unknown } | undefined)?.defaultValue
        : undefined;

  if (policyValue && typeof policyValue === 'object' && 'items' in policyValue) {
    return (policyValue as CatalogNetworkAttachmentList).items?.[0];
  }
  return policyValue as CatalogNetworkAttachment | undefined;
};

export const networkAttachmentFieldsFromPolicy = (
  policy: FieldPolicyLike<unknown>,
): { value: NetworkAttachmentFormFields; locked: boolean } => {
  const attachment = attachmentFromPolicy(policy);
  const virtualNetwork = resourceSelectValueFromReference(attachment?.virtualNetwork);
  const subnet = resourceSelectValueFromReference(attachment?.subnet);
  const securityGroups = (attachment?.securityGroups ?? []).map(resourceSelectValueFromReference);
  const hasCustomAttachment = Boolean(
    virtualNetwork.id ||
    virtualNetwork.name ||
    subnet.id ||
    subnet.name ||
    securityGroups.length > 0,
  );

  return {
    value: {
      useDefaultNetwork: !hasCustomAttachment,
      virtualNetwork: hasCustomAttachment ? virtualNetwork : emptyResourceSelectValue(),
      subnet: hasCustomAttachment ? subnet : emptyResourceSelectValue(),
      securityGroups,
    },
    locked: catalogFieldPolicyLocked(policy),
  };
};
