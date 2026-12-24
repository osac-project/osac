import { type Page, expect } from '@playwright/test';

import { listConnectPages, resourceExistsById } from './general/connect';
import { withDeleteGuard } from './general/delete_guard';
import { selectOption } from './general/form_controls';
import { waitForSettledList } from './general/list_page';
import { clickAndAwaitResponse } from './general/submit';
import { logProgress } from './general/test_progress';
import { openMainPageOption } from './main.page';
import {
  SecurityGroupCreatePage,
  SecurityGroupDeleteDialog,
  SecurityGroupDetailPage,
  SecurityGroupEditRulesModal,
  SecurityGroupsPage,
  securityGroupRuleFieldId,
} from '../../locators/security_groups';

export interface ReadyVirtualNetwork {
  id: string;
  name: string;
  cidr: string;
  project: string;
  label: string;
}

export interface CreateSecurityGroupParams {
  name: string;
  /** Omit when the page is opened with a locked virtual network. */
  network?: ReadyVirtualNetwork;
}

export const SECURITY_GROUP_CREATE_REQUEST = /\/api\/fulfillment\/[\w.]*\.SecurityGroups\/Create$/;
export const SECURITY_GROUP_UPDATE_REQUEST = /\/api\/fulfillment\/[\w.]*\.SecurityGroups\/Update$/;
export const SECURITY_GROUP_DELETE_REQUEST = /\/api\/fulfillment\/[\w.]*\.SecurityGroups\/Delete$/;

/** Count requests matching a service pattern from now on; call the result later. */
export const countMatchingRequests = (page: Page, pattern: RegExp): (() => number) => {
  let count = 0;
  page.on('request', (request) => {
    if (pattern.test(request.url())) {
      count += 1;
    }
  });
  return () => count;
};

const securityGroupTable = (page: Page) => page.getByRole(...SecurityGroupsPage.table);

const securityGroupRow = (page: Page, name: string) =>
  securityGroupTable(page)
    .getByRole('row')
    .filter({ has: page.getByRole('link', { name, exact: true }) });

const rowActionsToggle = (page: Page, name: string) =>
  page.getByRole('button', { name: `Actions for ${name}`, exact: true });

type SecurityGroupListState = 'empty' | 'error' | 'table';

/** Wait until the list settles on rows, an empty state, or an error. */
export const waitForSecurityGroupsList = (page: Page): Promise<SecurityGroupListState> =>
  waitForSettledList(page, {
    table: () => securityGroupTable(page),
    loadError: () => page.getByRole(...SecurityGroupsPage.loadErrorTitle),
    emptyState: () => page.getByText(...SecurityGroupsPage.emptyStateTitle),
    filteredEmptyState: () => page.getByText(...SecurityGroupsPage.filteredEmptyStateTitle),
    message: 'The security group list did not finish loading.',
  });

/** Open Networking > Security groups. */
export const openSecurityGroupsListPage = async (page: Page): Promise<void> => {
  await openMainPageOption(page, 'securityGroups');
  await expect(page.getByRole(...SecurityGroupsPage.pageTitle)).toBeVisible();
};

/** Open a network's details page and its Create security group action. */
export const openCreateSecurityGroupFromNetwork = async (
  page: Page,
  network: ReadyVirtualNetwork,
): Promise<void> => {
  await openMainPageOption(page, 'virtualNetworks');
  await page.getByRole('link', { name: network.name, exact: true }).first().click();
  await expect(page.getByRole('heading', { name: network.name, exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Create security group', exact: true }).click();
  await expect(page.getByRole(...SecurityGroupCreatePage.pageTitle)).toBeVisible();
};

/** Open the create page from the list. */
export const openCreateSecurityGroupPage = async (page: Page): Promise<void> => {
  await page.getByRole(...SecurityGroupsPage.createButton).click();
  await expect(page.getByRole(...SecurityGroupCreatePage.pageTitle)).toBeVisible();
};

/** READY virtual networks, from the same API the create page lists. */
export const readReadyVirtualNetworks = async (
  page: Page,
  timeoutMs = 30_000,
): Promise<ReadyVirtualNetwork[]> => {
  const items = await listConnectPages<Record<string, unknown>>(
    page,
    '/api/fulfillment/osac.public.v1.VirtualNetworks/List',
    {},
    timeoutMs,
  );
  const networks: ReadyVirtualNetwork[] = [];
  for (const item of items) {
    const metadata = item.metadata as { name?: string; project?: string } | undefined;
    const spec = item.spec as { ipv4Cidr?: string } | undefined;
    const status = item.status as { state?: unknown } | undefined;
    const state = typeof status?.state === 'string' ? status.state.toUpperCase() : '';
    const id = typeof item.id === 'string' ? item.id : '';
    const name = metadata?.name ?? id;
    const cidr = spec?.ipv4Cidr ?? '';
    const project = metadata?.project ?? '';
    if (id && state.endsWith('READY') && !state.endsWith('UNSPECIFIED')) {
      networks.push({ id, name, cidr, project, label: `${name} (${cidr})` });
    }
  }
  return networks;
};

/** Pick the configured READY network, otherwise the first one the API lists. */
export const pickReadyVirtualNetwork = async (
  page: Page,
  preferredName = process.env.OSAC_SECURITY_GROUP_VIRTUAL_NETWORK?.trim() ?? '',
): Promise<ReadyVirtualNetwork> => {
  const networks = await readReadyVirtualNetworks(page);
  const selected = preferredName
    ? networks.find((network) => network.name === preferredName)
    : networks[0];
  if (!selected) {
    throw new Error(
      preferredName
        ? `No READY virtual network named "${preferredName}" was found.`
        : 'The deployment lists no READY virtual network; security group flows need one.',
    );
  }
  return selected;
};

const ruleField = (
  page: Page,
  direction: 'inbound' | 'outbound',
  index: number,
  field: 'protocol' | 'port-from' | 'port-to' | 'ipv4-cidr',
) => page.locator(`#${securityGroupRuleFieldId(direction, index, field)}`);

/** Fill one rule row. Defaults match the row defaults; only pass what changes. */
export const fillRuleRow = async (
  page: Page,
  direction: 'inbound' | 'outbound',
  index: number,
  values: { protocol?: string; portFrom?: string; portTo?: string; cidr?: string },
): Promise<void> => {
  if (values.protocol) {
    await selectOption(
      page,
      [`#${securityGroupRuleFieldId(direction, index, 'protocol')}`],
      values.protocol,
      0,
      true,
    );
  }
  if (values.portFrom !== undefined) {
    await ruleField(page, direction, index, 'port-from').fill(values.portFrom);
  }
  if (values.portTo !== undefined) {
    await ruleField(page, direction, index, 'port-to').fill(values.portTo);
  }
  if (values.cidr !== undefined) {
    await ruleField(page, direction, index, 'ipv4-cidr').fill(values.cidr);
  }
};

const ruleSection = (page: Page, direction: 'inbound' | 'outbound', scope: 'create' | 'edit') => {
  if (scope === 'create') {
    return direction === 'inbound'
      ? page.getByRole(...SecurityGroupCreatePage.inboundSection)
      : page.getByRole(...SecurityGroupCreatePage.outboundSection);
  }
  return direction === 'inbound'
    ? page.getByRole(...SecurityGroupEditRulesModal.inboundSection)
    : page.getByRole(...SecurityGroupEditRulesModal.outboundSection);
};

export const addRule = async (
  page: Page,
  direction: 'inbound' | 'outbound',
  scope: 'create' | 'edit' = 'create',
): Promise<void> => {
  await ruleSection(page, direction, scope)
    .getByRole('button', { name: 'Add rule', exact: true })
    .click();
};

export const removeRule = async (
  page: Page,
  direction: 'inbound' | 'outbound',
  index: number,
  scope: 'create' | 'edit' = 'edit',
): Promise<void> => {
  await ruleSection(page, direction, scope)
    .getByRole('button', { name: 'Remove', exact: true })
    .nth(index)
    .click();
};

/** Click a submit control and return its response, failing on a non-2xx one. */
const submitAndAwait = async (
  page: Page,
  click: () => Promise<void>,
  urlPattern: RegExp,
  actionLabel: string,
) => {
  const response = await clickAndAwaitResponse(
    page,
    click,
    urlPattern,
    `${actionLabel} produced no response within 60 seconds.`,
  );
  if (!response.ok()) {
    const detail = (await response.text().catch(() => '')).replace(/\s+/g, ' ').trim();
    throw new Error(`${actionLabel} failed: ${detail || 'request rejected'}.`);
  }
  return response;
};

/**
 * Create a security group through the page and return its id from the Create
 * response, which binds cleanup to this run's resource.
 */
export const createSecurityGroup = async (
  page: Page,
  params: CreateSecurityGroupParams,
): Promise<string> => {
  logProgress('security-group-create', `Creating security group "${params.name}".`);
  await page.locator(...SecurityGroupCreatePage.name).fill(params.name);
  if (params.network) {
    await selectOption(page, SecurityGroupCreatePage.virtualNetwork, params.network.label, 0, true);
  }

  await addRule(page, 'inbound');
  await fillRuleRow(page, 'inbound', 0, {
    portFrom: '443',
    portTo: '443',
    cidr: '0.0.0.0/0',
  });
  await addRule(page, 'outbound');
  await fillRuleRow(page, 'outbound', 0, { protocol: 'All', cidr: '0.0.0.0/0' });

  const response = await submitAndAwait(
    page,
    () => page.getByRole(...SecurityGroupCreatePage.submit).click(),
    SECURITY_GROUP_CREATE_REQUEST,
    `Creating security group "${params.name}"`,
  );
  const created = (await response.json()) as { object?: { id?: string } };
  const id = created.object?.id;
  if (!id) {
    throw new Error(`The create response for "${params.name}" carried no object id.`);
  }
  await expect(page).toHaveURL(new RegExp(`/networking/security-groups/${id}(?:\\?.*)?$`));
  return id;
};

const ensureDetailsPage = async (page: Page, name: string): Promise<void> => {
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
};

/** Open a security group from the list and wait for its details page. */
export const openSecurityGroupDetails = async (page: Page, name: string): Promise<void> => {
  await openSecurityGroupsListPage(page);
  await waitForSecurityGroupsList(page);
  await page.getByRole('link', { name, exact: true }).click();
  await ensureDetailsPage(page, name);
};

/** Wait for the read-only rule cards of the single-page details view. */
export const waitForRuleCards = async (page: Page): Promise<void> => {
  await expect(page.getByRole('heading', { name: /^Inbound rules \(\d+\)$/ })).toBeVisible();
  await expect(page.getByRole('heading', { name: /^Outbound rules \(\d+\)$/ })).toBeVisible();
};

export const expectRulesReadOnly = async (page: Page): Promise<void> => {
  for (const label of ['Inbound rules', 'Outbound rules']) {
    const card = page
      .locator('.pf-v6-c-card')
      .filter({ has: page.getByRole('heading', { name: new RegExp(`^${label} `) }) });
    await expect(card.getByRole('button', { name: 'Add rule', exact: true })).toHaveCount(0);
    await expect(card.getByRole('button', { name: 'Edit', exact: true })).toHaveCount(0);
    await expect(card.getByRole('button', { name: 'Delete', exact: true })).toHaveCount(0);
  }
};

/** Verify the rule headings show the expected counts. */
export const expectRuleCounts = async (
  page: Page,
  inbound: number,
  outbound: number,
): Promise<void> => {
  await expect(
    page.getByRole('heading', { name: `Inbound rules (${inbound})`, exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole('heading', { name: `Outbound rules (${outbound})`, exact: true }),
  ).toBeVisible();
};

/** Open the Edit rules modal from the group's details page. */
export const openEditRulesModal = async (page: Page): Promise<void> => {
  await page.getByRole(...SecurityGroupDetailPage.editRules).click();
  await expect(page.getByRole(...SecurityGroupEditRulesModal.dialog)).toBeVisible();
};

/** Save the rules and return the Update response. */
export const saveRules = (page: Page) =>
  submitAndAwait(
    page,
    () => page.getByRole(...SecurityGroupEditRulesModal.save).click(),
    SECURITY_GROUP_UPDATE_REQUEST,
    'Saving security group rules',
  );

/** Verify the row exists and, when supplied, its rule counts. */
export const expectSecurityGroupListed = async (
  page: Page,
  name: string,
  options?: { inbound?: number; outbound?: number; project?: string },
): Promise<void> => {
  await waitForSecurityGroupsList(page);
  const row = securityGroupRow(page, name);
  await expect(row).toHaveCount(1, { timeout: 30_000 });
  if (options?.project) {
    await expect(row.locator('td[data-label="Project"]')).toHaveText(options.project);
  }
  if (options?.inbound !== undefined) {
    await expect(row.locator('td[data-label="Inbound Rules"]')).toHaveText(String(options.inbound));
  }
  if (options?.outbound !== undefined) {
    await expect(row.locator('td[data-label="Outbound Rules"]')).toHaveText(
      String(options.outbound),
    );
  }
};

/** Verify a named group is absent before creation. */
export const expectSecurityGroupNotListed = async (page: Page, name: string): Promise<void> => {
  const state = await waitForSecurityGroupsList(page);
  if (state === 'error') {
    throw new Error('The security group list failed to load, so absence cannot be verified.');
  }
  const matches = await securityGroupRow(page, name).count();
  if (matches > 0) {
    throw new Error(
      `Security group "${name}" already exists. Delete it, or run with a different ` +
        'OSAC_E2E_INSTANCE.',
    );
  }
};

const securityGroupExistsById = (page: Page, id: string): Promise<boolean> =>
  resourceExistsById(page, '/api/fulfillment/osac.public.v1.SecurityGroups/Get', id);

/**
 * Delete only the group this run recorded, by id. Without a record nothing is
 * touched: a row that happens to use the same name may belong to someone else.
 */
export const deleteSecurityGroupIfPresent = async (
  page: Page,
  name: string,
  expectedId: string | undefined,
): Promise<boolean> => {
  if (!expectedId) {
    logProgress(
      'security-group-delete',
      `No recorded id for "${name}"; leaving any same-named group in place.`,
    );
    return false;
  }

  await openSecurityGroupsListPage(page);
  await waitForSecurityGroupsList(page);
  await page.getByRole(...SecurityGroupsPage.searchInput).fill(name);

  const row = securityGroupRow(page, name);
  try {
    await expect(row).toHaveCount(1, { timeout: 10_000 });
  } catch {
    // Absence is resolved below against the recorded id, not the page alone.
  }
  if ((await row.count()) === 0) {
    if (await securityGroupExistsById(page, expectedId)) {
      throw new Error(
        `Security group "${name}" exists (${expectedId}) but has no visible row, so it ` +
          'cannot be deleted from here.',
      );
    }
    logProgress('security-group-delete', `Security group "${name}" is already absent.`);
    return false;
  }
  if ((await row.count()) > 1) {
    throw new Error(`Security group "${name}" matches more than one row; refusing to delete.`);
  }

  const blocked = await withDeleteGuard(
    page,
    SECURITY_GROUP_DELETE_REQUEST,
    expectedId,
    async () => {
      logProgress('security-group-delete', `Deleting security group "${name}".`);
      await rowActionsToggle(page, name).click();
      await page.getByRole(...SecurityGroupDeleteDialog.deleteMenuItem).click();
      const dialog = page.locator(...SecurityGroupDeleteDialog.dialog);
      await expect(dialog).toBeVisible();
      await expect(page.getByText(...SecurityGroupDeleteDialog.warning)).toBeVisible();
      await page.getByRole(...SecurityGroupDeleteDialog.confirmDelete).click();
      await expect(row).toHaveCount(0, { timeout: 60_000 });
    },
  );

  if (blocked) {
    throw new Error(blocked);
  }

  // The row can disappear as soon as the delete request is accepted while the
  // resource is still terminating. Confirm by id that the backend is done.
  await expect
    .poll(() => securityGroupExistsById(page, expectedId), {
      timeout: 120_000,
      intervals: [500, 1_000, 2_000],
      message: `Security group "${name}" still exists after the delete request.`,
    })
    .toBe(false);

  logProgress('security-group-delete', `Security group "${name}" was deleted.`);
  return true;
};
