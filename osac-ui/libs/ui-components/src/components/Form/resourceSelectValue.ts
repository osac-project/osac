export interface ResourceSelectValue {
  id: string;
  name: string;
  tenant?: string;
}

export const emptyResourceSelectValue = (): ResourceSelectValue => ({ id: '', name: '' });

export const resourceSelectValueFromReference = (
  reference?: ResourceSelectValue,
): ResourceSelectValue => ({
  id: reference?.id ?? '',
  name: reference?.name ?? '',
  ...(reference?.tenant ? { tenant: reference.tenant } : {}),
});
