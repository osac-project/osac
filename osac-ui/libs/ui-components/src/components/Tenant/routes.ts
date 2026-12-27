export const TENANTS_LIST_PATH = '/admin/tenants';

export const tenantDetailsPath = (tenantId: string): string =>
  `${TENANTS_LIST_PATH}/${encodeURIComponent(tenantId)}`;

export const tenantEditPath = (tenantId: string): string => `${tenantDetailsPath(tenantId)}/edit`;

export const tenantBreakglassCredentialsPath = (tenantId: string): string =>
  `${tenantDetailsPath(tenantId)}/breakglass-credentials`;

export const tenantBillingStepPath = (tenantId: string): string =>
  `${tenantEditPath(tenantId)}?step=billing`;
