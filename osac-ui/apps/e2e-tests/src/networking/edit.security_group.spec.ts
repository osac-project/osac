import { expect, test } from '@playwright/test';

import { loginAsTenantAdmin, resolveTenantAdminIdentity } from './identity';
import { forgetCreatedSecurityGroup, recordCreatedSecurityGroup } from './security_group_run_state';
import {
  securityGroupCancelName,
  securityGroupEditInboundPort,
  securityGroupEditName,
} from './security_group_test_data';
import { SecurityGroupEditRulesPage } from '../../../../libs/locators/security_groups';
import { testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  SECURITY_GROUP_UPDATE_REQUEST,
  addRule,
  countMatchingRequests,
  createSecurityGroup,
  expectRuleCounts,
  expectRulesReadOnly,
  fillRuleRow,
  openEditRulesPage,
  openRulesTab,
  openSecurityGroupDetails,
  pickReadyVirtualNetwork,
  removeRule,
  saveRules,
} from '../../../../libs/test-utils/src/security_groups.page';

test('adds an inbound rule and removes the outbound rule in one save', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'security-group-edit';
  const identity = await resolveTenantAdminIdentity();

  forgetCreatedSecurityGroup(securityGroupEditName);
  await testStep(flow, 'Log in as the tenant admin', () => loginAsTenantAdmin(page, identity));
  const network = await testStep(flow, 'Find a READY virtual network', () =>
    pickReadyVirtualNetwork(page),
  );

  await testStep(flow, `Create "${securityGroupEditName}"`, async () => {
    await page.goto('/networking/security-groups/create');
    const id = await createSecurityGroup(page, { name: securityGroupEditName, network });
    recordCreatedSecurityGroup(securityGroupEditName, id);
  });

  await testStep(flow, 'Open the group and verify the rules are read-only', async () => {
    await openSecurityGroupDetails(page, securityGroupEditName);
    await openRulesTab(page);
    await expectRulesReadOnly(page);
    await expectRuleCounts(page, 1, 1);
  });

  const updateRequests = countMatchingRequests(page, SECURITY_GROUP_UPDATE_REQUEST);

  await testStep(flow, 'Add an inbound rule and remove the outbound rule', async () => {
    await openEditRulesPage(page);
    await addRule(page, 'inbound', 'edit');
    await fillRuleRow(page, 'inbound', 1, {
      portFrom: securityGroupEditInboundPort,
      portTo: securityGroupEditInboundPort,
      cidr: '0.0.0.0/0',
    });
    await removeRule(page, 'outbound', 0, 'edit');
  });

  await testStep(flow, 'Save the complete rule lists', async () => {
    await saveRules(page);
    await expect(page).toHaveURL(new RegExp(`/networking/security-groups/[^/]+$`));
  });

  await testStep(flow, 'Verify exactly one Update request was sent', () =>
    Promise.resolve(expect(updateRequests()).toBe(1)),
  );

  await testStep(flow, 'Verify the Rules tab shows the saved counts', async () => {
    await openRulesTab(page);
    await expectRuleCounts(page, 2, 0);
  });
});

test('Cancel discards rule changes', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'security-group-edit-cancel';
  const identity = await resolveTenantAdminIdentity();

  forgetCreatedSecurityGroup(securityGroupCancelName);
  await testStep(flow, 'Log in as the tenant admin', () => loginAsTenantAdmin(page, identity));
  const network = await testStep(flow, 'Find a READY virtual network', () =>
    pickReadyVirtualNetwork(page),
  );

  await testStep(flow, `Create "${securityGroupCancelName}"`, async () => {
    await page.goto('/networking/security-groups/create');
    const id = await createSecurityGroup(page, { name: securityGroupCancelName, network });
    recordCreatedSecurityGroup(securityGroupCancelName, id);
  });

  const updateRequests = countMatchingRequests(page, SECURITY_GROUP_UPDATE_REQUEST);

  await testStep(flow, 'Add a rule and cancel', async () => {
    await openSecurityGroupDetails(page, securityGroupCancelName);
    await openEditRulesPage(page);
    await addRule(page, 'inbound', 'edit');
    await page.getByRole(...SecurityGroupEditRulesPage.cancel).click();
    await expect(page).toHaveURL(new RegExp('/networking/security-groups/[^/]+$'));
  });

  await testStep(flow, 'Verify no Update was sent and the counts are unchanged', async () => {
    expect(updateRequests()).toBe(0);
    await openRulesTab(page);
    await expectRuleCounts(page, 1, 1);
  });
});
