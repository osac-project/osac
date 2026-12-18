import { useOrganizationDirectory } from '../organizations/tenantDirectory';

export const useOrganizationNames = (enabled: boolean) => useOrganizationDirectory(enabled);
