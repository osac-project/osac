import { chromium } from 'playwright';
import { readFileSync } from 'fs';

const PASSWORD = readFileSync('/tmp/opencode/qa-user-password.txt', 'utf-8').trim();
const URL = 'https://osac-ui-demo.apps.test-infra-cluster-demo.redhat.com';
const OUT = '/tmp/opencode/qa/shots';

async function login(page, username) {
  await page.goto(URL, { waitUntil: 'networkidle', timeout: 30000 });
  // If already logged in, log out first
  const accountBtn = page.locator('button[aria-label*="account"], button[data-testid="account"]');
  if (await accountBtn.count() > 0) {
    // already logged in — just return
    return;
  }
  await page.waitForSelector('input[name="username"], input#username', { timeout: 15000 });
  await page.fill('input[name="username"], input#username', username);
  await page.click('button[type="submit"], input[type="submit"]');
  await page.waitForSelector('input[name="password"], input#password', { timeout: 15000 });
  await page.fill('input[name="password"], input#password', PASSWORD);
  await page.click('button[type="submit"], input[type="submit"]');
  await page.waitForURL('**/catalog**', { timeout: 30000 });
  await page.waitForTimeout(3000);
}

async function shot(page, name) {
  await page.waitForTimeout(2000);
  await page.screenshot({ path: `${OUT}/${name}.png`, fullPage: false });
  console.log(`shot: ${name}`);
}

const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
const context = await browser.newContext({
  ignoreHTTPSErrors: true,
  viewport: { width: 1920, height: 1080 },
  recordVideo: undefined,
});
const page = await context.newPage();
page.setDefaultTimeout(30000);

// === tenant1_admin: inbox, preferences, wizard, announcements ===
console.log('--- tenant1_admin ---');
await login(page, 'tenant1_admin');

// Shot 1: inbox with rows
await page.goto(`${URL}/notifications`, { waitUntil: 'networkidle' });
await page.waitForTimeout(4000);
await shot(page, 'pr-3472-notifications-inbox');

// Shot 2: preferences panel (tab)
const prefsTab = page.locator('button[role="tab"]', { hasText: /preferences/i });
if (await prefsTab.count() > 0) {
  await prefsTab.click();
  await page.waitForTimeout(3000);
  await shot(page, 'pr-3472-preferences-panel');
}

// Shot 3: wizard match step
const addButton = page.locator('a, button', { hasText: /add preference|create/i }).first();
if (await addButton.count() > 0) {
  await addButton.click();
  await page.waitForTimeout(3000);
  await shot(page, 'pr-3474-wizard-match-step');
  // go back
  await page.goto(`${URL}/notifications`, { waitUntil: 'networkidle' });
  await page.waitForTimeout(2000);
}

// Shot 4: broadcasts/announcements tab
const broadcastsTab = page.locator('button[role="tab"]', { hasText: /broadcasts/i });
if (await broadcastsTab.count() > 0) {
  await broadcastsTab.click();
  await page.waitForTimeout(3000);
  await shot(page, 'pr-3474-announcements-tab');
}

// Log out
await page.goto(`${URL}/notifications`, { waitUntil: 'networkidle' });
const menuBtn = page.locator('button[aria-label*="account"], [data-testid="user-menu"]').first();
if (await menuBtn.count() > 0) {
  await menuBtn.click();
  await page.waitForTimeout(1000);
  const logout = page.locator('a, button', { hasText: /log out|sign out/i }).first();
  if (await logout.count() > 0) {
    await logout.click();
    await page.waitForTimeout(3000);
  }
}

// === tenant1_user: drawer ===
console.log('--- tenant1_user ---');
await page.goto(URL, { waitUntil: 'networkidle' });
// clear cookies to force re-login
await context.clearCookies();
await page.goto(URL, { waitUntil: 'networkidle' });
await login(page, 'tenant1_user');

// Shot 5: bell + drawer open
const bell = page.locator('button[aria-label*="notification"], button[aria-label*="unread"]').first();
if (await bell.count() > 0) {
  await bell.click();
  await page.waitForTimeout(3000);
  await shot(page, 'pr-3473-notification-drawer');
}

await browser.close();
console.log('DONE');
