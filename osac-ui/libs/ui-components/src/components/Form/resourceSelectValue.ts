export interface ResourceSelectValue {
  id: string;
  name: string;
  /**
   * Tenant of the selected resource. References that omit the tenant resolve
   * in the owner's tenant, so a shared (global public) resource must be
   * referenced with its tenant explicitly.
   */
  tenant?: string;
}

export const emptyResourceSelectValue = (): ResourceSelectValue => ({ id: '', name: '' });

export const resourceSelectValueFromReference = (
  reference?: ResourceSelectValue,
): ResourceSelectValue => ({
  id: reference?.id ?? '',
  name: reference?.name ?? '',
  tenant: reference?.tenant || undefined,
});
