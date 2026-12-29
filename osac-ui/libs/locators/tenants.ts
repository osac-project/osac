type TenantsLocator =
  | readonly [
      role: 'link' | 'button' | 'heading' | 'textbox' | 'grid' | 'group' | 'dialog' | 'menuitem',
      options: { name: string; exact: true },
    ]
  | readonly [label: string]
  | readonly [selector: string];

export const TenantsMainPage = {
  pageTitle: ['heading', { name: 'Tenants', exact: true }],
  createTenant: ['link', { name: 'Register tenant', exact: true }],
  searchTenants: ['textbox', { name: 'Search tenants', exact: true }],
  listView: ['#list-view'],
  tenantsTable: ['grid', { name: 'Tenants', exact: true }],
  tenantRows: ['tbody tr'],
  tenantNameCell: ['td[data-label="Tenant"]'],
  tenantStatusCell: ['td[data-label="Status"]'],
  tenantPrimaryDomainCell: ['td[data-label="Primary domain"]'],
  tenantActionsToggle: ['button[aria-label^="Actions for "]'],
} as const satisfies Record<string, TenantsLocator>;

export const TenantsCreatePage = {
  createPageTitle: ['heading', { name: 'Register tenant', exact: true }],
  tenantsBreadcrumb: ['button', { name: 'Tenants', exact: true }],
  name: ['Tenant name'],
  primaryDomain: ['Primary email domain'],
  externalBillingId: ['External billing ID'],
  addDomain: ['button', { name: 'Add domain', exact: true }],
  next: ['button', { name: 'Next', exact: true }],
  register: ['button', { name: 'Register tenant', exact: true }],
  cancel: ['button', { name: 'Cancel', exact: true }],
} as const satisfies Record<string, TenantsLocator>;

export const TenantsCredentialsPage = {
  credentialsLink: ['link', { name: 'Credentials', exact: true }],
  revealValues: ['button', { name: 'Reveal values', exact: true }],
  hideValues: ['button', { name: 'Hide values', exact: true }],
  username: ['textbox', { name: 'Username', exact: true }],
  password: ['textbox', { name: 'Password', exact: true }],
} as const satisfies Record<string, TenantsLocator>;

export const TenantsDeletePage = {
  deleteMenuItem: ['menuitem', { name: 'Delete', exact: true }],
  deleteDialog: ['[role="dialog"][aria-labelledby="delete-confirm-title"]'],
  deleteTitle: ['#delete-confirm-title'],
  deleteWarning: [
    'This permanently deletes the tenant and all its resources. This action cannot be undone.',
  ],
  deleteButton: ['button', { name: 'Delete', exact: true }],
} as const satisfies Record<string, TenantsLocator>;
