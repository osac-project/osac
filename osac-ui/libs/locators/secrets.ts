import { deleteResourceModalIds } from '../ui-components/src/components/Resource/deleteResourceModalIds';

type SecretLocator =
  | readonly [
      role:
        | 'button'
        | 'dialog'
        | 'grid'
        | 'heading'
        | 'link'
        | 'listitem'
        | 'option'
        | 'radio'
        | 'textbox',
      options: { name: string; exact: true },
    ]
  | readonly [role: 'option', options: { name: RegExp }]
  | readonly [label: string]
  | readonly [selector: string];

// Keys without `satisfies` checking come from the SSH-key suite (OSAC-9202):
// its label-style entries do not fit SecretLocator, which the Windows
// user-data suite (OSAC-9680) uses for its own objects below.
export const SecretsPage = {
  title: ['heading', { name: 'Secrets', exact: true }],
  create: ['link', { name: 'Create secret', exact: true }],
  project: ['[id="metadata.project"]'],
  name: ['Name', { exact: true }],
  secretType: ['button', { name: 'Secret type', exact: true }],
  sshType: ['SSH public key', { exact: true }],
  enterValue: ['radio', { name: 'Enter value', exact: true }],
  publicKey: ['SSH public key', { exact: true }],
  next: ['button', { name: 'Next', exact: true }],
  review: ['Review', { exact: true }],
  submit: ['button', { name: 'Create', exact: true }],
  delete: ['button', { name: 'Delete', exact: true }],
  pageTitle: ['heading', { name: 'Secrets', exact: true }],
  table: ['grid', { name: 'Secrets', exact: true }],
  createButton: ['link', { name: 'Create secret', exact: true }],
  searchInput: ['textbox', { name: 'Search secrets', exact: true }],
  emptyStateTitle: ['No secrets found'],
  filteredEmptyStateTitle: ['No secrets match your filters'],
  loadErrorTitle: ['heading', { name: 'An error occurred', exact: true }],
} as const;

export const SecretCreateWizard = {
  pageTitle: ['heading', { name: 'Create secret', exact: true }],
  name: ['#metadata-name'],
  secretType: ['#secret-type'],
  // The option's accessible name is the label followed by its description.
  windowsUserDataOption: ['option', { name: /^Windows user data\b/ }],
  enterValueRadio: ['radio', { name: 'Enter value', exact: true }],
  windowsUserDataValue: ['textbox', { name: 'Windows user data', exact: true }],
  next: ['button', { name: 'Next', exact: true }],
  create: ['button', { name: 'Create', exact: true }],
} as const satisfies Record<string, SecretLocator>;

export const SecretDetailsPage = {
  revealValues: ['button', { name: 'Reveal values', exact: true }],
  hideValues: ['button', { name: 'Hide values', exact: true }],
  revealedUserData: ['textbox', { name: 'Secret value for userdata', exact: true }],
  delete: ['button', { name: 'Delete', exact: true }],
} as const satisfies Record<string, SecretLocator>;

export const SecretDeleteDialog = {
  dialog: [`[role="dialog"][aria-labelledby="${deleteResourceModalIds.title}"]`],
  warning: ['This permanently deletes the secret. This action cannot be undone.'],
  confirmDelete: ['button', { name: 'Delete', exact: true }],
} as const satisfies Record<string, SecretLocator>;

export type { SecretLocator };
