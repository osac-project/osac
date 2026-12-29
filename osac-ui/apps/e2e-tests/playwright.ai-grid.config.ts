import { defineConfig, devices } from '@playwright/test';

export default defineConfig({
  testDir: './src/ai-grid',
  outputDir: '../playwright/test-results/ai-grid',
  reporter: 'list',
  workers: 1,
  forbidOnly: !!process.env.CI,
  use: {
    ...devices['Desktop Chrome'],
    viewport: { width: 1440, height: 900 },
    baseURL: 'https://osac.test',
    locale: 'en',
    trace: 'retain-on-failure',
    actionTimeout: 8_000,
    launchOptions: { executablePath: process.env.AI_GRID_CHROMIUM },
  },
  projects: [{ name: 'OSAC shell' }, { name: 'Standalone console' }],
});
