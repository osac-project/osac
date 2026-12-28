import { type Page } from '@playwright/test';

import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';

export interface SecretTestIdentity {
  username: string;
  password: string;
  /** Account-menu role the login helper asserts. */
  userType: 'tenant_admin' | 'tenant_user';
}

/**
 * Resolve the tenant login for the Secret flows from an explicit pair. The
 * Secrets screens are open to every tenant persona, so the role label is
 * configurable: set OSAC_TENANT_USER_TYPE=tenant_user when the account has no
 * tenant-admin role.
 */
export const resolveSecretIdentity = (): SecretTestIdentity => {
  const username = process.env.OSAC_TENANT_ADMIN_USERNAME?.trim() ?? '';
  const password = process.env.OSAC_TENANT_ADMIN_PASSWORD ?? '';
  if (!username || !password.trim()) {
    throw new Error(
      'Set both OSAC_TENANT_ADMIN_USERNAME and OSAC_TENANT_ADMIN_PASSWORD to run the Secret flows.',
    );
  }
  const userType = process.env.OSAC_TENANT_USER_TYPE?.trim() || 'tenant_admin';
  if (userType !== 'tenant_admin' && userType !== 'tenant_user') {
    throw new Error('OSAC_TENANT_USER_TYPE must be tenant_admin or tenant_user.');
  }
  return { username, password, userType };
};

/** Log in as the configured tenant persona. */
export const loginForSecrets = async (page: Page, identity: SecretTestIdentity): Promise<void> => {
  await openAndLogin(page, '/', identity.username, identity.password, identity.userType);
};
