import { deleteResourceModalIds } from '../ui-components/src/components/Resource/deleteResourceModalIds';

const id = (value: string): readonly [string] => [`[id="${value}"]`];

type VmsLocator =
  | readonly [
      role:
        | 'button'
        | 'checkbox'
        | 'columnheader'
        | 'dialog'
        | 'grid'
        | 'heading'
        | 'link'
        | 'option'
        | 'radio'
        | 'radiogroup'
        | 'switch'
        | 'term'
        | 'textbox',
      options: { name: string; exact: true },
    ]
  | readonly [role: 'button', options: { name: RegExp }]
  | readonly [role: 'term']
  | readonly [label: string]
  | readonly [text: RegExp]
  | readonly [selector: string];

export const VmsMainPage = {
  pageTitle: ['heading', { name: 'Virtual machines', exact: true }],
  vmsTable: ['grid', { name: 'Virtual machines', exact: true }],
  vmRows: ['tbody tr'],
  vmNameCell: ['td[data-label="Name"]'],
  vmStatusCell: ['td[data-label="Status"]'],
  listView: id('list-view'),
  nameFilter: ['textbox', { name: 'Filter virtual machines by name', exact: true }],
  emptyState: ['No virtual machines found'],
  filteredEmptyState: ['No virtual machines are available yet.'],
  noMatchingState: ['No virtual machines match your filters'],
  errorState: ['heading', { name: 'An error occurred', exact: true }],
} as const satisfies Record<string, VmsLocator>;

/**
 * The read-only Storage section of the VM details page. The heading count is
 * dynamic (`Storage (N)`), so it is built by the page helpers that know N,
 * not by a static tuple here.
 */
export const VmStorageSection = {
  volumesGrid: ['grid', { name: 'Virtual machine volumes', exact: true }],
  conditionsGrid: ['grid', { name: 'Virtual machine conditions', exact: true }],
  actionsColumn: ['columnheader', { name: 'Actions', exact: true }],
  bootDiskLabel: ['Boot disk'],
  // Empty-state heading the section renders instead of the volumes table while
  // the PROVISIONED condition reports registration pending
  // (VmStorageEmptyState.tsx); driven by the registration-hold journey.
  registrationPendingHeading: ['heading', { name: 'Volume registration pending', exact: true }],
  // Condition-row contents in the conditions grid below the volumes: the type
  // cell shows the enum name without its prefix and the status cell shows True
  // or False as the details page humanizes them (detailFormatters.ts).
  conditionTypeProvisioned: [/^PROVISIONED$/],
  conditionStatusFalse: [/^False$/],
  conditionReasonCell: ['td[data-label="Reason"]'],
  helpButton: ['button', { name: 'Storage help', exact: true }],
  helpDialog: ['dialog', { name: 'Storage', exact: true }],
  pagination: ['.osac-vm-detail-table-pagination'],
  editControls: ['button', { name: /^(add|edit|copy)\b/i }],
  nextPage: ['button', { name: 'Go to next page', exact: true }],
  previousPage: ['button', { name: 'Go to previous page', exact: true }],
} as const satisfies Record<string, VmsLocator>;

export const VmDetailsPage = {
  pageTitle: ['h1.pf-v6-c-title'],
  statusTerm: ['term'],
  statusLabel: ['.pf-v6-c-label'],
  instanceTypeEditButton: ['button', { name: 'Edit instance type', exact: true }],
  conditionsTable: ['grid', { name: 'Virtual machine conditions', exact: true }],
  deleteButton: ['button', { name: 'Delete', exact: true }],
  deleteDialog: [`[role="dialog"][aria-labelledby="${deleteResourceModalIds.title}"]`],
  deleteTitle: [`#${deleteResourceModalIds.title}`],
  deleteCancel: ['button', { name: 'Cancel', exact: true }],
  deleteWarning: [
    /^This (?:permanently deletes the compute instance|also permanently deletes [1-9]\d* attached disks?)\. This action cannot be undone\.$/,
  ],
} as const satisfies Record<string, VmsLocator>;

export const VmDetailsActionButtons = {
  openConsole: ['button', { name: 'Open console', exact: true }],
  start: ['button', { name: 'Start', exact: true }],
  stop: ['button', { name: 'Stop', exact: true }],
  restart: ['button', { name: 'Restart', exact: true }],
} as const satisfies Record<string, VmsLocator>;

export const VmConsolePage = {
  vncViewerId: ['vnc-console-viewer'],
  serialViewerId: ['serial-console-viewer'],
  canvas: ['canvas'],
  terminalInput: ['textarea'],
  selectType: ['button', { name: 'Select console type', exact: true }],
  paste: ['button', { name: 'Paste from clipboard', exact: true }],
  serial: ['option', { name: 'Serial console', exact: true }],
  vnc: ['option', { name: 'VNC console', exact: true }],
} as const satisfies Record<string, VmsLocator>;

export const VmCreatePage = {
  catalogItemCards: ['[id^="catalog-item-card-"]'],
  catalogItemSelection: ['input[id^="selectedCatalogItem-"]'],
  project: id('metadata.project'),
  vmName: id('metadata-name'),
  vmNameHelperError: id('metadata-name-helper-error'),
  vmNameHelperDescription: id('metadata-name-helper-description'),
  vmInstanceTypeHelperError: id('vm-instance-type-helper-error'),
  bootDiskHelperError: id('vm-boot-disk-size-helper-error'),
  diskImage: id('disk-image'),
  instanceType: id('vm-instance-type'),
  bootDisk: id('vm-boot-disk-size'),
  bootStorageTier: id('vm-boot-disk-storage-tier'),
  storageTier: ['[id^="vm-additional-disk-"][id$="-storage-tier"]'],
  addDisk: ['button', { name: 'Add disk', exact: true }],
  additionalDiskSize: ['input[id^="vm-additional-disk-"][id$="-size"]'],
  useTenantDefaultNetwork: id('spec.networking.networkAttachment.value-choice-default'),
  autoExternalIp: id('spec.networking.autoExternalIpAttachment.value'),
  guestOsRadiogroup: ['radiogroup', { name: 'Select guest operating system', exact: true }],
  guestOsCard: ['.pf-v6-c-card'],
  guestOsCardLabel: ['label.pf-v6-c-radio__label'],
  guestOsSelectedBadge: [/^Selected$/],
  sshPublicKey: id('spec-sshKey-value'),
  cloudInit: id('inline-user-data'),
  next: ['button', { name: 'Next', exact: true }],
  create: ['button', { name: 'Create', exact: true }],
  // The server's submission error renders in the wizard footer's inline
  // danger alert (OSACWizardFooter). PF6 inline alerts do not set
  // role="alert", so the container is located by its PatternFly classes.
  submissionError: ['.pf-v6-c-wizard__footer .pf-v6-c-alert.pf-m-danger'],
  configurationHeading: ['heading', { name: 'Configuration', exact: true }],
  storageHeading: ['heading', { name: 'Storage', exact: true }],
  userDataProvided: ['Provided (hidden)'],
} as const satisfies Record<string, VmsLocator>;
