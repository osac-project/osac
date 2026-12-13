import { test } from '@playwright/test';

import { loginAsTenantAdmin, resolveTenantAdminIdentity } from './identity';
import { createdSecurityGroups, forgetCreatedSecurityGroups } from './security_group_run_state';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { deleteSecurityGroupIfPresent } from '../../../../libs/test-utils/src/security_groups.page';

test('removes only the security groups this run recorded', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'security-group-delete';
  const identity = await resolveTenantAdminIdentity();
  const recorded = createdSecurityGroups();

  await testStep(flow, 'Log in as the tenant admin', () => loginAsTenantAdmin(page, identity));

  if (recorded.length === 0) {
    logProgress(flow, 'No security group was recorded by this instance; nothing to delete.');
    return;
  }

  for (const group of recorded) {
    await testStep(flow, `Delete "${group.name}" (${group.id})`, () =>
      deleteSecurityGroupIfPresent(page, group.name, group.id),
    );
  }

  forgetCreatedSecurityGroups();
  logProgress(flow, 'Recorded security groups were removed.');
});
