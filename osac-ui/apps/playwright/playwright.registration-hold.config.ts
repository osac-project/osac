import { defineConfig, devices } from '@playwright/test';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import baseConfig from './playwright.config';

/**
 * Dedicated Playwright config for the registration-hold journey
 * (OSAC-9419, TC-UI-03 / TC-UI-06). The disruptive project is deliberately
 * NOT registered in the default playwright.config.ts: a default invocation
 * there must never be able to arm the hold and restart the fulfillment
 * controller alongside unrelated projects. Select it explicitly through the
 * runner's full_vm_registration_hold tag (which passes this config) or a
 * direct --config invocation — an umbrella that silently skipped an opt-in
 * flow would be a coverage gap with a tag that lies (OSAC-9681).
 *
 * The project needs a controller-patching kubeconfig plus the
 * registration-hold binary (OSAC_REGISTRATION_HOLD_* settings, see
 * apps/e2e-tests/container/README.md).
 */
const prerequisites = new Set([
  'vmaas-storage-prerequisites',
  'vmaas-storage-prerequisites-delete',
]);

const vmaasDir = path.join(path.dirname(fileURLToPath(import.meta.url)), '../e2e-tests/src/vmaas');

export default defineConfig({
  ...baseConfig,
  projects: [
    // The hold journey's prerequisite/teardown chain, unchanged from the
    // default config so provisioning and cleanup behave identically.
    ...(baseConfig.projects ?? []).filter(({ name }) => prerequisites.has(name ?? '')),
    {
      name: 'vmaas-storage-registration-hold',
      testDir: vmaasDir,
      testMatch: /storage\.registration-hold\.spec\.ts/,
      workers: 1,
      fullyParallel: false,
      retries: 0,
      use: { ...devices['Desktop Chrome'], actionTimeout: 30_000, trace: 'off', video: 'off' },
      dependencies: ['vmaas-storage-prerequisites'],
    },
  ],
});
