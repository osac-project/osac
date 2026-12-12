import type { NotFound } from '../../components/states/NotFoundState';

/** What an organization's page says when the organization doesn't exist. */
export const organizationNotFound = (id: string, listPath: string): NotFound => ({
  what: 'Organization',
  name: id,
  listPath,
  listLabel: 'Organizations',
});
