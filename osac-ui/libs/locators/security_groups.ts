import { deleteResourceModalIds } from '../ui-components/src/components/Resource/deleteResourceModalIds';

type SecurityGroupLocator =
  | readonly [
      role:
        | 'button'
        | 'cell'
        | 'columnheader'
        | 'grid'
        | 'gridcell'
        | 'group'
        | 'heading'
        | 'link'
        | 'menuitem'
        | 'option'
        | 'row'
        | 'tab'
        | 'textbox',
      options: { name: string; exact: true },
    ]
  | readonly [label: string]
  | readonly [selector: string];

const id = (value: string): readonly [string] => [`#${value}`];

export const SecurityGroupsPage = {
  pageTitle: ['heading', { name: 'Security groups', exact: true }],
  table: ['grid', { name: 'Security groups', exact: true }],
  createButton: ['button', { name: 'Create security group', exact: true }],
  searchInput: ['textbox', { name: 'Search security groups', exact: true }],
  emptyStateTitle: ['No security groups found'],
  filteredEmptyStateTitle: ['No security groups match your filters'],
  loadErrorTitle: ['heading', { name: 'An error occurred', exact: true }],
} as const satisfies Record<string, SecurityGroupLocator>;

export const SecurityGroupCreatePage = {
  pageTitle: ['heading', { name: 'Create security group', exact: true }],
  virtualNetwork: id('security-group-virtual-network'),
  name: id('metadata-name'),
  inboundSection: ['group', { name: 'Inbound rules', exact: true }],
  outboundSection: ['group', { name: 'Outbound rules', exact: true }],
  submit: ['button', { name: 'Create', exact: true }],
  cancel: ['button', { name: 'Cancel', exact: true }],
} as const satisfies Record<string, SecurityGroupLocator>;

export const SecurityGroupDetailPage = {
  detailsTab: ['tab', { name: 'Details', exact: true }],
  rulesTab: ['tab', { name: 'Rules', exact: true }],
  editRules: ['button', { name: 'Edit rules', exact: true }],
} as const satisfies Record<string, SecurityGroupLocator>;

export const SecurityGroupEditRulesPage = {
  pageTitle: ['heading', { name: 'Edit rules', exact: true }],
  inboundSection: ['group', { name: 'Inbound rules', exact: true }],
  outboundSection: ['group', { name: 'Outbound rules', exact: true }],
  save: ['button', { name: 'Save', exact: true }],
  cancel: ['button', { name: 'Cancel', exact: true }],
} as const satisfies Record<string, SecurityGroupLocator>;

export const SecurityGroupDeleteDialog = {
  dialog: [`[role="dialog"][aria-labelledby="${deleteResourceModalIds.title}"]`],
  title: id(deleteResourceModalIds.title),
  warning: [
    'This will permanently delete the security group and all its rules. This action cannot be undone.',
  ],
  deleteMenuItem: ['menuitem', { name: 'Delete', exact: true }],
  confirmDelete: ['button', { name: 'Delete', exact: true }],
} as const satisfies Record<string, SecurityGroupLocator>;

/** Security group rule field ids, shared by the create and edit pages. */
export const securityGroupRuleFieldId = (
  direction: 'inbound' | 'outbound',
  index: number,
  field: 'protocol' | 'port-from' | 'port-to' | 'ipv4-cidr',
): string => {
  const formDirection = direction === 'inbound' ? 'ingress' : 'egress';
  return `${formDirection}-${index}-${field}`;
};

export type { SecurityGroupLocator };
