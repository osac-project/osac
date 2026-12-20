import { createContext, useContext } from 'react';

export const STANDALONE_ORGANIZATION_LIST = '/organizations';

export const OrganizationListPathContext = createContext(STANDALONE_ORGANIZATION_LIST);

export const useOrganizationListPath = () => useContext(OrganizationListPathContext);

export const organizationDetailsPath = (listPath: string, id: string) => `${listPath}/${encodeURIComponent(id)}`;
