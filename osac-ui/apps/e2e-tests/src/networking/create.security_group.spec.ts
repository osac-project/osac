import { expect, test } from '@playwright/test';

import { loginAsTenantAdmin, resolveTenantAdminIdentity } from './identity';
import { forgetCreatedSecurityGroup, recordCreatedSecurityGroup } from './security_group_run_state';
import { securityGroupCreateName } from './security_group_test_data';
import { SecurityGroupCreatePage } from '../../../../libs/locators/security_groups';
import { countMatchingRequests } from '../../../../libs/test-utils/src/general/request_count';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  SECURITY_GROUP_CREATE_REQUEST,
  createSecurityGroup,
  expectSecurityGroupListed,
  expectSecurityGroupNotListed,
  openCreateSecurityGroupFromNetwork,
  openCreateSecurityGroupPage,
  openSecurityGroupsListPage,
  pickReadyVirtualNetwork,
} from '../../../../libs/test-utils/src/security_groups.page';

test('creates a security group with inbound and outbound rules', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'security-group-create';
  const identity = await resolveTenantAdminIdentity();

  // Keep a recorded id from an interrupted run out of the way before recreating.
  forgetCreatedSecurityGroup(securityGroupCreateName);

  await testStep(flow, 'Log in as the tenant admin', () => loginAsTenantAdmin(page, identity));
  await testStep(flow, 'Open Networking > Security groups', () => openSecurityGroupsListPage(page));
  await testStep(flow, `Verify "${securityGroupCreateName}" does not exist`, () =>
    expectSecurityGroupNotListed(page, securityGroupCreateName),
  );

  const network = await testStep(flow, 'Find a READY virtual network', () =>
    pickReadyVirtualNetwork(page),
  );
  logProgress(flow, `Using virtual network "${network.name}".`);

  await testStep(flow, 'Open the create security group page', () =>
    openCreateSecurityGroupPage(page),
  );

  const createRequests = countMatchingRequests(page, SECURITY_GROUP_CREATE_REQUEST);

  const id = await testStep(
    flow,
    `Create "${securityGroupCreateName}" with one inbound and one outbound rule`,
    () => createSecurityGroup(page, { name: securityGroupCreateName, network }),
  );

  await testStep(flow, 'Record the created group id for cleanup', () =>
    Promise.resolve(recordCreatedSecurityGroup(securityGroupCreateName, id)),
  );
  await testStep(flow, 'Verify exactly one Create request was sent', () =>
    Promise.resolve(expect(createRequests()).toBe(1)),
  );

  await testStep(flow, 'Verify the group is listed with its rule counts', async () => {
    await openSecurityGroupsListPage(page);
    await expectSecurityGroupListed(page, securityGroupCreateName, {
      inbound: 1,
      outbound: 1,
      // The list renders an empty project as "Root" (tenant scope), like the UI table.
      project: network.project || 'Root',
    });
  });
});

test('pre-fills and locks the create page opened from a network', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'security-group-create-from-network';
  const identity = await resolveTenantAdminIdentity();

  await testStep(flow, 'Log in as the tenant admin', () => loginAsTenantAdmin(page, identity));
  const network = await testStep(flow, 'Find a READY virtual network', () =>
    pickReadyVirtualNetwork(page),
  );

  await testStep(flow, 'Open the create page from the network details page', () =>
    openCreateSecurityGroupFromNetwork(page, network),
  );

  await testStep(flow, 'Verify the network is selected and locked', async () => {
    await expect(page).toHaveURL(
      (url) =>
        url.pathname === '/networking/security-groups/create' &&
        url.searchParams.get('virtualNetwork') === network.id,
    );
    const field = page.locator(...SecurityGroupCreatePage.virtualNetwork);
    await expect(field).toContainText(network.name);
    await expect(field).toBeDisabled();
  });

  await testStep(flow, 'Verify Cancel returns to the network', async () => {
    await page.getByRole(...SecurityGroupCreatePage.cancel).click();
    await expect(page).toHaveURL(
      new RegExp(`/networking/virtual-networks/${encodeURIComponent(network.id)}$`),
    );
  });
});
