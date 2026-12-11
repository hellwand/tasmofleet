import type { Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1335): the environment says what a device is for, so a person can tell the offline devices that matter from
// the bench devices that are off on purpose. It is set on the Edit page and must then show where the device is looked
// at (the list's Environment column, the phone card, the device header) and narrow the list together with the health
// filter. On a phone the Environment select is in the Filters fold, which must say that it narrows the list.
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const labOn = "lamp-1m";
const labOff = "plug-4m";
let app: App;
let env: Devenv;

test.describe.configure({ mode: "serial" });
test.beforeAll(async () => {
  test.setTimeout(180_000);
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});
test.use({ extraHTTPHeaders: adam });

async function deviceHref(page: Page, name: string): Promise<string> {
  await page.goto(app.url + "/devices");
  return (await page.getByRole("link", { name, exact: true }).first().getAttribute("href"))!;
}

async function setLab(page: Page, name: string) {
  const href = await deviceHref(page, name);
  await page.goto(app.url + href + "/edit");
  await page.getByRole("combobox", { name: "Environment" }).selectOption("lab");
  await Promise.all([page.waitForURL((u) => !u.pathname.endsWith("/edit")), page.getByRole("button", { name: "Save changes" }).click()]);
  return href;
}

const row = (page: Page, name: string) => page.locator('table[data-table="devices"] tbody tr').filter({ has: page.getByRole("link", { name, exact: true }) });

test("Lab set on the Edit page shows in the column and the header, and narrows with the health filter", async ({ page }) => {
  test.setTimeout(150_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  const href = await setLab(page, labOn);
  await setLab(page, labOff);

  await page.goto(app.url + "/devices");
  const cell = row(page, labOn).locator('td[data-label="Environment"]');
  await expect(cell.locator(".tag")).toHaveText("LAB Lab"); // the code, then the full word for a screen reader
  await expect(cell.locator(".tag .sr-only")).toHaveText("Lab");
  await expect(cell.locator(".tag")).not.toHaveClass(/tag-strong/);
  // every other device stayed production, the emphasized tag
  const other = page.locator('table[data-table="devices"] td[data-label="Environment"] .tag-strong').first();
  await expect(other).toContainText("PROD");
  await expect(page.locator('table[data-table="devices"] thead th', { hasText: "Environment" })).toBeVisible();
  await expectNoOverflow(page, "devices with the Environment column");

  await page.goto(app.url + href);
  const head = page.locator(".devhd-name");
  await expect(head.locator(".dv-st + .tag")).toHaveText("LAB Lab");

  // pull the plug of one lab device: lab AND offline leaves that one, not the online lab device nor the rest
  const r = await fetch(env.vars.DEVENV_CONTROL_URL + "/device/" + labOff + "/off", { method: "POST" });
  expect(r.status).toBe(204);
  await expect(async () => {
    await page.goto(app.url + "/devices?environment=lab&health=offline");
    await expect(page.locator('table[data-table="devices"] tbody tr')).toHaveCount(1, { timeout: 1_000 });
  }).toPass({ timeout: 90_000 });
  await expect(row(page, labOff)).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Environment" })).toHaveValue("lab");
  await page.goto(app.url + "/devices?environment=lab");
  await expect(page.locator('table[data-table="devices"] tbody tr')).toHaveCount(2);
});

test("on a phone the Environment select is in the Filters fold, which counts it", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto(app.url + "/devices?environment=lab");
  const summary = page.locator(".dv-filters > summary");
  await expect(summary).toHaveText("Filters (1)");
  await expect(page.getByRole("combobox", { name: "Environment" })).toBeHidden();
  await summary.click();
  const pick = page.getByRole("combobox", { name: "Environment" });
  await expect(pick).toBeVisible();
  await expect(pick).toHaveValue("lab");
  // the cards show the tag right after the status badge
  const card = page.locator("li.dcard").filter({ hasText: labOn });
  await expect(card.locator(".dcard-st + .tag")).toHaveText("LAB Lab");
  // All clears it, and the fold no longer counts it
  await Promise.all([page.waitForURL((u) => !u.search.includes("environment=lab")), pick.selectOption("")]);
  await expect(summary).toHaveText("Filters");
  await expectNoOverflow(page, "devices at 375 with the Environment filter");
});
