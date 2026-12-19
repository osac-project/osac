"use strict";

const assert = require("node:assert/strict");
const {execFileSync} = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const {before, after, test} = require("node:test");
const {pathToFileURL} = require("node:url");
const {chromium} = require("playwright");
const axe = require("axe-core");

const root = path.resolve(__dirname, "../..");
const source = path.join(__dirname, "fixtures/demo.json");
const fixture = JSON.parse(fs.readFileSync(source, "utf8"));
assert.equal(fixture.mode, "fixture");
const lanes = ["draft", "review", "hold", "waiting", "queued", "merged"];
const allPRs = [701, 702, 703, 704, 705, 706, 707, 708, 709, 710, 711];
const modes = {authored: "Authored PRs", review: "Direct review requests", both: "Both"};
const longLogin = `fixture-${"x".repeat(31)}`;
const python = process.env.PYTHON || "python3";
const scratch = fs.mkdtempSync(path.join(os.tmpdir(), "kanban-filter-test-"));
const pages = {};
let browser;

function renderVariant(name, change) {
  const snapshot = structuredClone(fixture);
  change(snapshot);
  const data = path.join(scratch, `${name}.json`);
  const output = path.join(scratch, `${name}.html`);
  fs.writeFileSync(data, JSON.stringify(snapshot));
  execFileSync(python, [path.join(__dirname, "render.py"), "--data", data,
    "--output", output, "--allow-fixture"], {cwd: root});
  pages[name] = pathToFileURL(output).href;
}

before(async () => {
  const site = path.join(scratch, "site");
  fs.mkdirSync(site);
  fs.writeFileSync(path.join(site, "dashboards.json"), "[]\n");
  execFileSync(python, [path.join(__dirname, "publish.py"), "--site-root", site,
    "--fixture", source, "--allow-fixture"], {cwd: root});
  pages.default = pathToFileURL(path.join(site, "storage-pr-kanban/index.html")).href;
  renderVariant("unknown-requests", (snapshot) => {
    for (const card of snapshot.cards) {
      Object.assign(card.review_requests, {status: "unavailable", value: null, observed_at: null});
    }
  });
  renderVariant("empty-requests", (snapshot) => {
    for (const card of snapshot.cards) {
      Object.assign(card.review_requests, {status: "known", value: [], observed_at: snapshot.generated_at});
    }
  });
  renderVariant("legacy-authors", (snapshot) => {
    for (const card of snapshot.cards) delete card.author;
  });
  renderVariant("incomplete-collection", (snapshot) => {
    snapshot.availability = "partial";
    snapshot.open_pull_requests = {status: "unavailable", count: null};
  });
  renderVariant("no-cards", (snapshot) => {
    snapshot.cards = [];
    snapshot.open_pull_requests.count = 0;
    snapshot.recent_merges.count = 0;
  });
  renderVariant("many-users", (snapshot) => {
    for (let i = 0; i < 40; i++) {
      const card = JSON.parse(JSON.stringify(snapshot.cards[0]).replaceAll("/701", `/${800 + i}`));
      card.number = 800 + i;
      card.title = `Fictional long-list PR ${i + 1}`;
      card.author.value = i === 0 ? longLogin : `fixture-author-${String(i).padStart(2, "0")}`;
      card.review_requests.value = [{kind: "user", identifier: `fixture-reviewer-${String(i).padStart(2, "0")}`, as_code_owner: null}];
      snapshot.cards.push(card);
      snapshot.open_pull_requests.count++;
    }
  });
  browser = await chromium.launch({headless: true});
});

after(async () => {
  if (browser) await browser.close();
  fs.rmSync(scratch, {recursive: true, force: true});
});

async function openFixture(t, variant = "default", options = {}) {
  const context = await browser.newContext({viewport: {width: 1920, height: 1080}, ...options});
  const page = await context.newPage();
  const errors = [];
  const network = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await context.route(/^https?:/, (route) => {
    network.push(route.request().url());
    return route.abort();
  });
  t.after(async () => {
    try {
      assert.deepEqual(errors, [], "No script or CSP errors");
      assert.deepEqual(network, [], "The filter must not make network requests");
      const state = await context.storageState();
      assert.deepEqual(state.cookies, [], "No authentication or tracking cookies");
      assert.deepEqual(state.origins, [], "No persisted browser state");
    } finally {
      await context.close();
    }
  });
  await page.goto(pages[variant]);
  return page;
}

function userChoice(page, user) {
  return page.getByRole("group", {name: "GitHub user", exact: true})
    .getByRole("radio", {name: user ? `@${user}` : "Everyone", exact: true});
}

function workChoice(page, mode) {
  return page.getByRole("group", {name: "Work shown", exact: true})
    .getByRole("radio", {name: modes[mode], exact: true});
}

async function select(page, user, mode) {
  await userChoice(page, user).check();
  await workChoice(page, mode).check();
}

async function expectPRs(page, expected, counts, total = allPRs.length) {
  const numbers = await page.locator(".pr-card:visible").evaluateAll((cards) =>
    cards.map((card) => Number(card.dataset.pr.split("#").pop())).sort((a, b) => a - b));
  assert.deepEqual(numbers, expected);
  assert.equal(new Set(numbers).size, numbers.length, "Each PR is shown once");
  assert.equal(await page.locator("#visible-card-count").textContent(), String(expected.length));
  assert.match(await page.locator("#filter-summary").textContent(),
    new RegExp(`Showing ${expected.length} of ${total} observed PRs`));
  assert.deepEqual(await page.locator(".lane .count").allTextContents(), counts.map(String));
  assert.deepEqual(await page.locator(".lane").evaluateAll((items) => items.map((item) => item.dataset.lane)), lanes);
  for (let i = 0; i < lanes.length; i++) {
    const lane = page.locator(`[data-lane="${lanes[i]}"]`);
    assert.equal(await lane.locator(".empty").isVisible(), counts[i] === 0);
    assert.match(await lane.locator(".count").getAttribute("aria-label"), new RegExp(`^${counts[i]} of `));
  }
}

for (const width of [1920, 320]) {
  test(`83 users remain browsable and searchable at ${width}px without changing selection`, async (t) => {
    const page = await openFixture(t, "many-users", {viewport: {width, height: 900}});
    const values = await page.locator('#github-user input[type="radio"]').evaluateAll((radios) => radios.map((radio) => radio.value));
    assert.equal(values.length, 84, "Everyone plus every projected user, with no truncation");
    assert.equal(new Set(values).size, 84);
    const height = await page.locator("#github-user").evaluate((group) => Math.round(group.getBoundingClientRect().height));
    assert.ok(height < 600, `Long user group stays compact: ${height}px`);
    assert.equal(await page.locator("#github-user-choices").evaluate((choices) => choices.scrollHeight > choices.clientHeight), true);
    const queue = await page.locator(".pr-card .queue").evaluateAll((items) => items.map((item) => item.outerHTML));
    await select(page, longLogin, "authored");
    await expectPRs(page, [800], [1, 0, 0, 0, 0, 0], 51);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    const search = page.getByRole("searchbox", {name: "Find a GitHub user"});
    await search.fill("@FIXTURE-REVIEWER-39");
    assert.equal(await userChoice(page, longLogin).isChecked(), true);
    assert.equal(await userChoice(page, "fixture-reviewer-39").isVisible(), true);
    assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 3);
    assert.equal(await workChoice(page, "authored").isChecked(), true);
    await expectPRs(page, [800], [1, 0, 0, 0, 0, 0], 51);
    await search.fill("no-such-fixture-user");
    assert.match(await page.locator("#user-choice-summary").textContent(), /^0 of 83 users match/);
    assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 2);
    assert.equal(await userChoice(page, "").isVisible(), true);
    assert.equal(await userChoice(page, longLogin).isChecked(), true);
    await page.getByRole("button", {name: "Clear search", exact: true}).click();
    assert.equal(await search.inputValue(), "");
    assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 84);
    await expectPRs(page, [800], [1, 0, 0, 0, 0, 0], 51);
    await select(page, "fixture-reviewer-39", "review");
    await expectPRs(page, [839], [1, 0, 0, 0, 0, 0], 51);
    await search.fill("no-such-fixture-user");
    await select(page, "", "review");
    await expectPRs(page, [...allPRs, ...Array.from({length: 40}, (_, i) => 800 + i)], [41, 2, 1, 2, 4, 1], 51);
    assert.equal(await search.inputValue(), "no-such-fixture-user");
    assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 1);
    await page.getByRole("button", {name: "Clear search", exact: true}).click();
    assert.equal(await userChoice(page, "").isChecked(), true);
    assert.equal(await workChoice(page, "review").isChecked(), true);
    assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 84);
    assert.deepEqual(await page.locator(".pr-card .queue").evaluateAll((items) => items.map((item) => item.outerHTML)), queue);
    await page.evaluate(axe.source);
    const audit = await page.evaluate(async () => axe.run(document, {runOnly: ["wcag2a", "wcag2aa", "wcag21aa"]}));
    assert.deepEqual(audit.violations.map(({id}) => id), []);
    if (process.env.KANBAN_TEST_OUTPUT) {
      fs.mkdirSync(process.env.KANBAN_TEST_OUTPUT, {recursive: true});
      await page.locator("#work-filter").screenshot({path: path.join(process.env.KANBAN_TEST_OUTPUT, `${width}-long-list.png`)});
    }
    t.diagnostic(`83 fictional users at ${width}px: ${height}px user group; zero axe violations`);
  });
}

test("search, both chip groups and reset work with a keyboard in a long list", async (t) => {
  const page = await openFixture(t, "many-users", {viewport: {width: 320, height: 900}});
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  assert.equal(await page.locator(":focus").getAttribute("id"), "user-search-query");
  await page.keyboard.type("fixture-reviewer-39");
  await page.keyboard.press("Tab");
  assert.equal(await page.locator(":focus").getAttribute("id"), "user-search-clear");
  await page.keyboard.press("Tab");
  assert.equal(await userChoice(page, "").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("ArrowRight");
  assert.equal(await userChoice(page, "fixture-reviewer-39").isChecked(), true);
  await expectPRs(page, [839], [1, 0, 0, 0, 0, 0], 51);
  await page.keyboard.press("Tab");
  assert.equal(await workChoice(page, "both").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("ArrowLeft");
  assert.equal(await workChoice(page, "review").isChecked(), true);
  await page.keyboard.press("Shift+Tab");
  assert.equal(await userChoice(page, "fixture-reviewer-39").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Space");
  assert.equal(await page.locator(":focus").getAttribute("id"), "user-search-query");
  assert.equal(await page.locator("#user-search-query").inputValue(), "");
  assert.equal(await userChoice(page, "fixture-reviewer-39").isChecked(), true);
  assert.equal(await workChoice(page, "review").isChecked(), true);
  assert.equal(await page.locator("#github-user .filter-chip:visible").count(), 84);
  await expectPRs(page, [839], [1, 0, 0, 0, 0, 0], 51);
});

test("Everyone defaults to all six lanes; choices are deduplicated public individuals", async (t) => {
  const page = await openFixture(t);
  assert.equal(await userChoice(page, "").isChecked(), true);
  assert.equal(await workChoice(page, "both").isChecked(), true);
  assert.equal(await page.getByRole("combobox").count(), 0);
  assert.equal(await page.locator("#user-search").isVisible(), false);
  assert.deepEqual(await page.locator("#github-user .filter-chip").allTextContents(),
    ["Everyone", "@fixture-author", "@fixture-other", "@fixture-reviewer"]);
  await expectPRs(page, allPRs, [1, 2, 1, 2, 4, 1]);
});

test("authored mode spans all lanes and keeps authored cards with unknown reviews", async (t) => {
  const page = await openFixture(t);
  await select(page, "fixture-author", "authored");
  await expectPRs(page, [701, 703, 704, 705, 709, 710], [1, 1, 1, 1, 1, 1]);
  assert.match(await page.locator('[data-pr$="#710"] .requests').textContent(), /unavailable/);
  assert.doesNotMatch(await page.locator("#filter-coverage").textContent(), /Review requests/);
});

test("direct mode includes partial known requests and excludes team requests and known empty", async (t) => {
  const page = await openFixture(t);
  await select(page, "fixture-reviewer", "review");
  await expectPRs(page, [702, 704, 707, 711], [0, 1, 0, 2, 1, 0]);
  assert.match(await page.locator('[data-pr$="#703"] .requests').textContent(), /Team: @example-storage\/fixture-reviewer/);
  assert.match(await page.locator('[data-pr$="#705"] .requests').textContent(), /No pending review requests/);
  assert.match(await page.locator('[data-pr$="#704"] .requests').textContent(), /incomplete/);
  assert.match(await page.locator("#filter-coverage").textContent(), /unavailable on 1 card; incomplete on 1 card/);
  assert.match(await page.locator("#filter-coverage").textContent(), /matches and user choices may be missing/);
  assert.match(await page.locator('[data-pr$="#711"] .author').textContent(), /Author unavailable/);
});

test("Both unions case-insensitive roles without duplicating a card", async (t) => {
  const page = await openFixture(t);
  await select(page, "fixture-reviewer", "authored");
  await expectPRs(page, [702, 706], [0, 1, 0, 0, 1, 0]);
  await workChoice(page, "both").check();
  await expectPRs(page, [702, 704, 706, 707, 711], [0, 1, 0, 2, 2, 0]);
  assert.equal(await page.locator('[data-pr$="#702"]:visible').count(), 1);
});

test("no-match state is useful and Everyone restores all cards in every mode", async (t) => {
  const page = await openFixture(t);
  await select(page, "fixture-author", "review");
  await expectPRs(page, [], [0, 0, 0, 0, 0, 0]);
  assert.equal(await page.locator("#filter-empty").isVisible(), true);
  assert.match(await page.locator("#filter-empty").textContent(), /Choose Everyone/);
  for (const mode of ["review", "authored", "both"]) {
    await select(page, "", mode);
    await expectPRs(page, allPRs, [1, 2, 1, 2, 4, 1]);
    assert.equal(await page.locator("#filter-empty").isVisible(), false);
  }
});

test("native chip groups work with Tab and arrow keys without a pointer", async (t) => {
  const page = await openFixture(t);
  await page.keyboard.press("Tab");
  assert.equal(await page.locator(":focus").textContent(), "Skip to pull requests");
  await page.keyboard.press("Tab");
  assert.equal(await userChoice(page, "").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("ArrowDown");
  assert.equal(await userChoice(page, "fixture-author").isChecked(), true);
  await expectFocusedChip(userChoice(page, "fixture-author"));
  await page.keyboard.press("Tab");
  assert.equal(await workChoice(page, "both").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("ArrowRight");
  assert.equal(await workChoice(page, "authored").isChecked(), true);
  await expectFocusedChip(workChoice(page, "authored"));
  await expectPRs(page, [701, 703, 704, 705, 709, 710], [1, 1, 1, 1, 1, 1]);
  await page.keyboard.press("ArrowDown");
  assert.equal(await workChoice(page, "review").isChecked(), true);
  await expectPRs(page, [], [0, 0, 0, 0, 0, 0]);
  await page.keyboard.press("Tab");
  assert.equal(await page.locator(":focus").getAttribute("href"), "#lane-draft");
  await page.keyboard.press("Shift+Tab");
  assert.equal(await workChoice(page, "review").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("Shift+Tab");
  assert.equal(await userChoice(page, "fixture-author").evaluate((radio) => radio === document.activeElement), true);
  await page.keyboard.press("ArrowLeft");
  assert.equal(await userChoice(page, "").isChecked(), true);
  await expectPRs(page, allPRs, [1, 2, 1, 2, 4, 1]);
});

async function expectFocusedChip(radio) {
  assert.deepEqual(await radio.evaluate((input) => {
    const chip = getComputedStyle(input.labels[0]);
    return {
      focused: input === document.activeElement,
      checked: input.checked,
      singleSelection: input.closest("fieldset").querySelectorAll("input:checked").length === 1,
      nativeIndicator: getComputedStyle(input).appearance !== "none",
      selectedWeight: Number(chip.fontWeight) >= 600,
      focusOutline: chip.outlineStyle !== "none" && parseFloat(chip.outlineWidth) >= 2,
    };
  }), {focused: true, checked: true, singleSelection: true, nativeIndicator: true, selectedWeight: true, focusOutline: true});
}

test("44px chip labels support touch selection in both groups on a narrow screen", async (t) => {
  const page = await openFixture(t, "default", {viewport: {width: 320, height: 780}, hasTouch: true});
  await userChoice(page, "fixture-reviewer").locator("..").tap();
  await workChoice(page, "review").locator("..").tap();
  assert.equal(await userChoice(page, "fixture-reviewer").isChecked(), true);
  assert.equal(await workChoice(page, "review").isChecked(), true);
  await expectPRs(page, [702, 704, 707, 711], [0, 1, 0, 2, 1, 0]);
  await userChoice(page, "").locator("..").tap();
  await expectPRs(page, allPRs, [1, 2, 1, 2, 4, 1]);
});

test("filtering never rewrites queue positions, scopes, or timestamps", async (t) => {
  const page = await openFixture(t);
  const before = await page.locator(".pr-card .queue").evaluateAll((items) => items.map((item) => item.outerHTML));
  await select(page, "fixture-reviewer", "authored");
  assert.equal(await page.locator('[data-pr$="#706"] .queue strong').textContent(), "Position 5");
  assert.equal(await page.locator('[data-pr$="#705"]').isVisible(), false);
  await select(page, "fixture-other", "authored");
  assert.equal(await page.locator('[data-pr$="#708"] .queue strong').textContent(), "Position unavailable");
  assert.match(await page.locator('[data-pr$="#708"] .queue').textContent(), /release\/v1/);
  await select(page, "", "both");
  assert.deepEqual(await page.locator(".pr-card .queue").evaluateAll((items) => items.map((item) => item.outerHTML)), before);
});

test("unavailable reviews do not erase authored matches or masquerade as empty", async (t) => {
  const page = await openFixture(t, "unknown-requests");
  await select(page, "fixture-reviewer", "review");
  await expectPRs(page, [], [0, 0, 0, 0, 0, 0]);
  assert.match(await page.locator("#filter-coverage").textContent(), /unavailable on 11 cards/);
  await workChoice(page, "both").check();
  await expectPRs(page, [702, 706], [0, 1, 0, 0, 1, 0]);
});

test("known empty reviews produce no direct matches and no review uncertainty warning", async (t) => {
  const page = await openFixture(t, "empty-requests");
  await select(page, "fixture-reviewer", "review");
  await expectPRs(page, [], [0, 0, 0, 0, 0, 0]);
  assert.equal(await page.locator("#filter-coverage").isVisible(), false);
  assert.match(await page.locator('[data-pr$="#710"] .requests').textContent(), /No pending review requests observed/);
});

test("older snapshots with no author preserve known review matches and disclose missing authors", async (t) => {
  const page = await openFixture(t, "legacy-authors");
  assert.deepEqual(await page.locator("#github-user .filter-chip").allTextContents(), ["Everyone", "@fixture-reviewer"]);
  await select(page, "fixture-reviewer", "both");
  await expectPRs(page, [702, 704, 707, 711], [0, 1, 0, 2, 1, 0]);
  assert.match(await page.locator("#filter-coverage").textContent(), /Author unavailable on 11 cards/);
});

test("collection gaps and empty snapshots are explicit", async (t) => {
  const page = await openFixture(t, "incomplete-collection");
  await select(page, "fixture-author", "authored");
  await expectPRs(page, [701, 703, 704, 705, 709, 710], [1, 1, 1, 1, 1, 1]);
  assert.match(await page.locator("#filter-coverage").textContent(), /Collection is incomplete/);
  await page.goto(pages["no-cards"]);
  assert.equal(await page.locator("#filter-empty").textContent(), "No PR cards were collected in this snapshot.");
  assert.equal(await page.locator("#github-user input[type=radio]").count(), 1);
  assert.deepEqual(await page.locator(".count").allTextContents(), ["0", "0", "0", "0", "0", "0"]);
});

for (const width of [1920, 390, 320]) {
  test(`actual board fits and passes accessibility checks at ${width}px`, async (t) => {
    const page = await openFixture(t, "default", {viewport: {width, height: 900}});
    for (const filtered of [false, true]) {
      if (filtered) await select(page, "fixture-reviewer", "both");
      assert.deepEqual(await page.evaluate(() => ({
        pageFits: document.documentElement.scrollWidth <= innerWidth,
        cardsFit: Array.from(document.querySelectorAll(".pr-card:not([hidden])")).every((card) => card.scrollWidth <= card.clientWidth),
        lanesVisible: Array.from(document.querySelectorAll(".lane")).every((lane) => getComputedStyle(lane).display !== "none"),
        controlsFit: Array.from(document.querySelectorAll(".filter-chip")).every((chip) => {
          const rect = chip.getBoundingClientRect();
          return rect.right <= innerWidth && rect.left >= 0 && rect.height >= 44;
        }),
      })), {pageFits: true, cardsFit: true, lanesVisible: true, controlsFit: true});
      await page.evaluate(axe.source);
      const audit = await page.evaluate(async () => axe.run(document, {runOnly: ["wcag2a", "wcag2aa", "wcag21aa"]}));
      assert.deepEqual(audit.violations.map(({id, nodes}) => ({id, targets: nodes.map((node) => node.target)})), []);
      if (process.env.KANBAN_TEST_OUTPUT) {
        fs.mkdirSync(process.env.KANBAN_TEST_OUTPUT, {recursive: true});
        await page.screenshot({path: path.join(process.env.KANBAN_TEST_OUTPUT, `${width}-${filtered ? "filtered" : "everyone"}.png`), fullPage: true});
      }
    }
    t.diagnostic(`Chromium ${browser.version()}; no overflow; axe WCAG A/AA: 0 violations before and after filtering`);
  });
}

for (const [variant, count, laneCounts] of [["default", 11, [1, 2, 1, 2, 4, 1]], ["many-users", 51, [41, 2, 1, 2, 4, 1]]]) {
  test(`without JavaScript the ${variant} mobile board shows Everyone and all six lanes`, async (t) => {
    const page = await openFixture(t, variant, {javaScriptEnabled: false, viewport: {width: 320, height: 844}});
    assert.equal(await page.locator(".pr-card:visible").count(), count);
    assert.equal(await page.locator(".lane:visible").count(), 6);
    assert.equal(await page.locator("#work-filter").isVisible(), false);
    assert.match(await page.locator("noscript").textContent(), /Showing Everyone/);
    assert.deepEqual(await page.locator(".count").allTextContents(), laneCounts.map(String));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  });
}
