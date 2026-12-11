import { test, expect, type Page } from "../support/fixtures";
import { App, startApp } from "../support/stack";

// The policy overview (#197 WP5): the rule table's order is the precedence. Drag, the menu's Move
// entries without JavaScript, the disabled row and the old links that are no longer a page.
let app: App;
test.beforeAll(async () => {
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLICY_RULES: JSON.stringify([
        { name: "Rule A", command: "SaveData", want: "0" },
        { name: "Rule B", command: "TelePeriod", want: "300", severity: "info" },
        { name: "Rule C", command: "SetOption0", want: "0" },
      ]),
    },
  });
});
test.afterAll(async () => {
  await app?.stop();
});

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const operator = { "X-authentik-username": "olga", "X-authentik-groups": "ops" };

const names = (page: Page) => page.locator("section#rules tbody td.p1 a").allTextContents();
const hrefOf = async (page: Page, name: string) => (await page.locator("td.p1 a", { hasText: name }).getAttribute("href"))!;

// Why: the order is the precedence, so dragging a row must store exactly the new order, and the
// rule keeps its id (a link to a rule follows the rule, not its slot).
test("drag a row to reorder: the order is stored and every rule keeps its id", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/policy");
  expect(await names(page)).toEqual(["Rule A", "Rule B", "Rule C"]);
  const idC = await hrefOf(page, "Rule C");
  const rows = page.locator("section#rules tbody tr");
  await rows.nth(2).locator(".drag-handle").dragTo(rows.nth(0), { targetPosition: { x: 20, y: 2 } });
  await expect(page.getByText("Rule saved")).toBeVisible();
  expect(await names(page)).toEqual(["Rule C", "Rule A", "Rule B"]);
  expect(await hrefOf(page, "Rule C"), "Rule C keeps its id when it moves to the top").toBe(idC);
});

// Why (#1138): the order is the precedence, and a keyboard user must be able to set it. The handle is a real button named
// after its rule (at least 24 px, WCAG 2.5.8); Enter opens Move up / Move down, and the row itself is not draggable, so a
// press on its link or text no longer starts a drag.
test("keyboard: Tab to the handle, Enter, Move down reorders; the row is not draggable", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/policy");
  const before = await names(page);
  const first = before[0];
  const handleName = `Move ${first}`;
  let reached = false;
  for (let i = 0; i < 60 && !reached; i++) {
    await page.keyboard.press("Tab");
    reached = await page.evaluate((n) => document.activeElement?.getAttribute("aria-label") === n, handleName);
  }
  expect(reached, `Tab reaches the handle "${handleName}"`).toBe(true);
  const handle = page.getByLabel(handleName, { exact: true });
  const box = (await handle.boundingBox())!;
  expect(Math.min(box.width, box.height), "the handle is at least 24 px").toBeGreaterThanOrEqual(24);
  const row = page.locator("section#rules tbody tr").first();
  expect(await row.evaluate((el) => (el as HTMLElement).draggable), "the row is not draggable").toBe(false);
  expect(await handle.evaluate((el) => (el as HTMLElement).draggable), "the handle is the drag source").toBe(true);
  await page.keyboard.press("Enter");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("button", { name: `Move down: ${first}` }).first()).toBeFocused();
  await page.keyboard.press("Enter");
  const ruleLinks = page.locator("section#rules tbody td.p1 a");
  await expect(ruleLinks).toHaveText([before[1], first, ...before.slice(2)]);
  // and back, by the handle's menu with the mouse, so the other tests start from the order they expect
  await page.getByLabel(`Move ${first}`, { exact: true }).click();
  await page.getByRole("button", { name: `Move up: ${first}` }).first().click();
  await expect(ruleLinks).toHaveText(before);
});

// Why (#1138): a drag that starts on the row's text (to select it) or on its link must not reorder the rules: before, the
// whole row was the drag source and a slip of the mouse moved a rule and stored the order. Only the handle drags.
test("a drag that starts on the row's text reorders nothing", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/policy");
  const before = await names(page);
  const posts: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST") posts.push(r.url());
  });
  const rows = page.locator("section#rules tbody tr");
  const from = (await rows.nth(2).locator("td[data-label=Setting]").boundingBox())!;
  const to = (await rows.nth(0).boundingBox())!;
  await page.mouse.move(from.x + 10, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(to.x + 200, to.y + 4, { steps: 12 });
  await page.mouse.up();
  // a negative: give a (wrongly started) drag the time its dragend and form post need
  await page.waitForTimeout(500);
  expect(posts, "no order was posted").toEqual([]);
  expect(await names(page)).toEqual(before);
});

// Why: Move up / Move down in the row menu are the way to reorder on a phone and without
// JavaScript (a <details> menu and plain form posts).
test("without JavaScript the row menu moves a rule down and back up", async ({ browser }) => {
  const ctx = await browser.newContext({ javaScriptEnabled: false, extraHTTPHeaders: admin });
  const page = await ctx.newPage();
  await page.goto(app.url + "/policy");
  const before = await names(page);
  const first = before[0];
  // the buttons are named after their rule (#1138: "Move down: <rule>"), and the row has two menus (handle and Actions)
  await page.getByLabel(`Actions for ${first}`).click();
  await page.getByRole("button", { name: `Move down: ${first}` }).click();
  expect(await names(page)).toEqual([before[1], first, ...before.slice(2)]);
  await page.getByLabel(`Actions for ${first}`).click();
  await page.getByRole("button", { name: `Move up: ${first}` }).click();
  expect(await names(page)).toEqual(before);
  await ctx.close();
});

// Why: a switched-off rule says so in words and says it is not checked. It is not drawn at
// half opacity: that dropped its text below the AA contrast (#1071, contrast-dim.spec.ts measures it).
test("a disabled rule says Disabled and is not checked", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/policy");
  await page.getByLabel("Actions for Rule B").click();
  await page.getByRole("button", { name: "Disable" }).click();
  const row = page.locator("section#rules tbody tr", { hasText: "Rule B" });
  await expect(row).toContainText("Disabled");
  await expect(row).toContainText("not checked while disabled");
  await page.getByLabel("Actions for Rule B").click();
  await page.getByRole("button", { name: "Enable" }).click();
  await expect(row).not.toContainText("Disabled");
  await expect(row).not.toContainText("not checked while disabled");
});

// Why: the editor left the overview. Old bookmarks are not redirected (no compatibility shims) but
// must show the overview, not an error.
test("old ?edit= and ?new= links show the overview", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  for (const q of ["?edit=1", "?new=1", "?v=abc"]) {
    const res = await page.goto(app.url + "/policy" + q);
    expect(res!.status()).toBe(200);
    await expect(page.locator("section#rules")).toBeVisible();
    await expect(page.locator("input[name=command]")).toHaveCount(0);
  }
});

// Why: operators look and run the check; they get no handle, no menu, no Pause and no New rule.
test("an operator sees the table without handle, menu, Pause or New rule", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/policy");
  await expect(page.locator("section#rules tbody tr")).toHaveCount(3);
  await expect(page.locator(".drag-handle")).toHaveCount(0);
  await expect(page.getByLabel(/^Actions for/)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Pause" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "New rule" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Run now" })).toBeVisible();
});

// Why: the first row's menu opens below its button, not over the tiles above (the menu's direction
// follows the room in the viewport at the moment of opening).
test("the first row's menu opens downwards", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/policy");
  const row = page.locator("section#rules tbody tr").first();
  await row.getByLabel(/^Actions for/).click();
  const btn = (await row.getByLabel(/^Actions for/).boundingBox())!;
  const body = (await row.locator("details:has(summary[aria-label^='Actions for']) .rowmenu-body").boundingBox())!;
  expect(body.y, "the menu starts below its button").toBeGreaterThanOrEqual(btn.y + btn.height - 1);
});

// Why (#1086): the four count tiles and the live-check tile took about 400 px of a phone before the first rule
// (the first row started near y = 700), so the list the page is about was below the fold. The counts are one
// sentence under the title now, with the live check beside its buttons, and the list starts above y = 450.
// Why 412 and not 400 (#1169): phone touch targets are 44 px, a design-system rule. That adds 12 px to the policy
// header (390 -> 402 at 40 px targets), so the bound moved by the same amount. The intent is unchanged: the first
// rule is visible in the first phone screen without scrolling (the screen is 812 px tall).
// #1271: the phone type is 17 px with 1.5 line height; the summary sentence and the live check's state wrap one line
// more and the first rule measures 443 px, so the bound is 450 (the first rule is still on the 812 px screen).
// The state is the one at page load, no waiting: a fresh page, the rules and no devices.
test("phone: the first rule starts above 450 px, under one summary line", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto(app.url + "/policy");
  await expect(page.locator(".pol-sum-line")).toHaveText("0 of 0 compliant · 0 deviating · 0 not judged");
  await expect(page.locator(".itile")).toHaveCount(0);
  const top = await page.locator("section#rules tbody tr").first().evaluate((el) => el.getBoundingClientRect().top + window.scrollY);
  expect(top, "the first rule row starts above y = 450").toBeLessThan(450);
  // the two live-check buttons stay inside the screen and are the 44 px a phone control is
  for (const name of ["Run now", "Pause"]) {
    const box = (await page.locator("#live-tile").getByRole("button", { name, exact: true }).boundingBox())!;
    expect(box.x + box.width, `${name} is inside the screen`).toBeLessThanOrEqual(375);
    expect(box.height, `${name} is a phone touch target`).toBeGreaterThanOrEqual(44);
  }
});
