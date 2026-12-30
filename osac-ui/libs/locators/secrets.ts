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
} as const;
