import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// "Make compliant" from the Deviating devices tab, against the simulator fleet: a live check (the policy
// overview's Run now, whose banner has the one action Show) finds the deviation, the plan page shows the exact
// command, Run applies it as a transaction and the rule page then shows the device as compliant.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv();
  const fwPort = await freePort(); // the transaction pages come with the firmware server
  app = await startApp({
    env: {
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLICY_RULES: JSON.stringify([
        { command: "PowerOnState", want: "2", note: "e2e target" },
        { name: "LED hint", command: "LedState", want: "3", severity: "info" },
      ]),
    },
  });
  expect(app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created: lamp-1m");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

// Why: without JavaScript "Make compliant…" on the Deviating devices tab posts and the plan is a page: the exact
// commands, the reasons a device is left out, and Run. (The overview's banner has no Make compliant: one action.)
test("make compliant without JavaScript: the plan is a page", async ({ browser }) => {
  const ctx = await browser.newContext({ javaScriptEnabled: false, extraHTTPHeaders: admin });
  const page = await ctx.newPage();
  await page.goto(app.url + "/policy");
  await page.getByRole("button", { name: "Run now" }).click(); // a form: the values are read live
  await page.goto(app.url + "/policy/deviations");
  await page.getByRole("button", { name: /^Make compliant…/ }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(/^Make \d+ devices? compliant$/);
  await expect(page.getByText(/^TasmoFleet changes these settings on \d+ devices? now\./)).toBeVisible();
  await expect(page.locator(".pol-fix-cmd .mono").first()).toHaveText(/^PowerOnState 2$/);
  await expect(page.getByRole("button", { name: "Make compliant", exact: true })).toBeVisible();
  await ctx.close();
});

// Why (#1239): the admin decides on the plan page whether to tick a hint, so each row says what the setting does
// and links the Tasmota docs; the help is no part of the label (a click on it must not tick the box). The footer
// is one centred line at 1280 px (hint, Cancel, Update plan, Make compliant) and the hint sits above the buttons at 375.
test("the plan explains each setting; the footer lines up; a click on the help leaves the box alone", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/policy");
  await page.getByRole("button", { name: "Run now" }).click();
  await expect(page.locator(".banner", { hasText: "deviate from a required rule" })).toBeVisible({ timeout: 60_000 });
  await page.goto(app.url + "/policy/deviations?q=plug-4m-http");
  await page.getByRole("link", { name: "Device →" }).first().click();
  await page.getByRole("button", { name: "Make compliant…" }).click();

  const card = page.locator(".pol-fix-card", { hasText: "plug-4m-http" });
  await expect(card.locator(".pol-fix-cmd .mono")).toHaveText(["PowerOnState 2"]);
  const required = card.locator(".pol-fix-help").first();
  await expect(required).toContainText("What the relay does after the device gets power");
  await expect(required.getByRole("link", { name: "Tasmota docs" })).toHaveAttribute("href", /Commands\/#poweronstate$/);

  const hint = page.getByRole("checkbox", { name: /LED hint/ });
  const help = card.locator(".pol-fix-opt .pol-fix-help");
  await expect(help).toContainText("What the status LED shows");
  await expect(hint).toHaveAccessibleDescription(/What the status LED shows/);
  await help.click({ position: { x: 2, y: 2 } });
  await expect(hint).not.toBeChecked();

  // the footer: tick the hint so that the stale-plan hint shows, then compare the four items
  await hint.check();
  const items = [page.locator("[data-plan-stale]"), page.getByRole("link", { name: "Cancel" }), page.getByRole("button", { name: "Update plan" }), page.getByRole("button", { name: "Make compliant", exact: true })];
  await expect(items[0]).toBeVisible();
  const at = async () => Promise.all(items.map(async (i) => (await i.boundingBox())!));
  let b = await at();
  const mid = (x: { y: number; height: number }) => x.y + x.height / 2;
  for (const x of b.slice(1)) expect(Math.abs(mid(x) - mid(b[0]))).toBeLessThanOrEqual(1);
  expect(b[0].x).toBeLessThan(b[1].x);
  expect(b[1].x).toBeLessThan(b[2].x);
  expect(b[2].x).toBeLessThan(b[3].x);
  await page.setViewportSize({ width: 375, height: 800 });
  b = await at();
  expect(b[0].y + b[0].height).toBeLessThanOrEqual(b[1].y + 1); // the hint wraps above the buttons
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test("make compliant: operators see no action, admins review the plan, run it and end compliant", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/policy");
  await page.getByRole("button", { name: "Run now" }).click();
  // the banner names the Required deviation; an operator may look, not fix
  const alert = page.locator(".banner", { hasText: "deviate from a required rule" });
  await expect(alert).toBeVisible({ timeout: 60_000 });
  await expect(page.getByRole("button", { name: /Make compliant/ })).toHaveCount(0);
  await page.goto(app.url + "/policy/deviations");
  await expect(page.getByRole("button", { name: /Make compliant/ })).toHaveCount(0);
  await page.goto(app.url + "/policy");
  await page.locator("td.p1 a").first().click(); // the only rule: its page
  const ruleURL = page.url();
  const opRow = page.locator("#rule-devices tr").filter({ hasText: "plug-4m-http" });
  await expect(opRow).toBeVisible();
  // an operator is not shown the wanted value 2; the age of the read ("live · 2 s") is no value, and it reads 2 s when the page is slow
  await expect(opRow).not.toContainText(/\b2\b(?! (s|min|h)\b)/);

  // the admin's banner has the one action Show; the plan opens from the Deviating devices tab
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/policy");
  await expect(alert.getByRole("link", { name: "Show", exact: true })).toHaveAttribute("href", /\/policy\/deviations$/);
  await expect(page.getByRole("button", { name: /Make compliant/ })).toHaveCount(0);
  await alert.getByRole("link", { name: "Show", exact: true }).click();
  await expect(page).toHaveURL(/\/policy\/deviations$/);
  await page.getByRole("button", { name: /^Make compliant…/ }).click();
  await expect(page.locator(".pol-fix-card", { hasText: "plug-4m-http" })).toContainText("PowerOnState 2");
  await expect(page.locator(".pol-fix-foot input[type=checkbox]")).toHaveCount(0); // the plan plus Run, no confirmation tick
  await page.getByRole("button", { name: "Make compliant", exact: true }).click();

  await expect(page).toHaveURL(/\/transactions\/\d+/);
  await expect(page.getByRole("heading", { name: "Make compliant", level: 1 })).toBeVisible();
  await expect(page.locator(".upd-dev", { hasText: "plug-4m-http" }).getByText("Verified", { exact: true }).first()).toBeVisible({ timeout: 60_000 });

  // the rule page lists the devices that still deviate: the fixed one is gone
  await page.goto(ruleURL + "?show=deviate");
  await expect(page.locator("#rule-devices")).toBeVisible();
  await expect(page.locator("#rule-devices tr").filter({ hasText: "plug-4m-http" })).toHaveCount(0);

  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("Make compliant (device)").first()).toBeVisible();
});
