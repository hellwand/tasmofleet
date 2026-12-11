import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { frameScroll } from "../support/devicelist";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#239): OTA URL and Group topic are optional device-list columns (hidden until chosen in the
// Columns menu). An OTA URL is the longest value a cell holds, so it must be cut off by its cell
// with the whole value on hover, never widen the table or the page. They sort like the others.
// UX_SHOTS=<dir> keeps screenshots (375 and 1280, light and dark).
const shots = process.env.UX_SHOTS;
const LONG_TAG = "a-tag-of-fifty-characters-wider-than-its-cell-0123";
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

let app: App;
let env: Devenv;

test.beforeAll(async () => {
  test.setTimeout(240_000);
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  const pick = ["lamp-1m", "plug-4m"];
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(Object.fromEntries(pick.map((n) => [n, env.devices[n]])))]);
  // tags for the Tags column test (the import carries none): lamp-1m two, one of them as long as the Edit page allows
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  try {
    db.exec("PRAGMA busy_timeout=5000");
    const set = db.prepare("UPDATE devices SET tags=? WHERE name=?");
    set.run(JSON.stringify(["kitchen", LONG_TAG]), "lamp-1m");
    set.run(JSON.stringify(["garden"]), "plug-4m");
  } finally {
    db.close();
  }
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const table = (page: Page) => page.locator('table[data-table="devices"]');

test("OTA URL and Group topic are optional columns, cut off by the cell and sortable", async ({ page }) => {
  await page.setExtraHTTPHeaders(adam);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(app.url + "/devices");
  await expect(page.getByRole("row").filter({ hasText: "lamp-1m" }).getByText("Online", { exact: true }).first()).toBeVisible({ timeout: 40_000 });
  // hidden by default
  await expect(table(page).locator("thead th", { hasText: "OTA URL" })).toBeHidden();
  await expect(table(page).locator("thead th", { hasText: "Group topic" })).toBeHidden();

  await page.locator("details.colmenu > summary").first().click();
  await page.locator("details.colmenu").first().getByRole("checkbox", { name: "OTA URL" }).check();
  await page.locator("details.colmenu").first().getByRole("checkbox", { name: "Group topic" }).check();
  await expect(table(page).locator("thead th", { hasText: "OTA URL" })).toBeVisible();
  await expect(table(page).locator("thead th", { hasText: "Group topic" })).toBeVisible();

  // a read value is cut off by its cell, the whole value is the title, nothing widens the page
  const ota = table(page).locator('td[data-label="OTA URL"] .dv-trunc[title]').first();
  await expect(ota).toBeVisible({ timeout: 40_000 });
  const full = (await ota.getAttribute("title"))!;
  expect(full).toMatch(/^https?:\/\//);
  // the Group topic cell holds all four group topics (#1005): the first, "+N" for the others, and all of them in its title
  await expect(table(page).locator('td[data-label="Group topic"] .dv-gt[title]').first()).toBeVisible();
  const cut = await ota.evaluate((e) => e.scrollWidth > e.clientWidth);
  expect(cut, `${full} should be longer than its cell`).toBe(true);
  await expectNoOverflow(page, "devices with OTA URL and Group topic");

  // sorting by the new headers works (close the Columns menu first, its hint lies over the header)
  await page.locator("details.colmenu > summary").first().click();
  await table(page).locator("thead th a", { hasText: "OTA URL" }).click();
  await expect(page).toHaveURL(/sort=otaurl/);
  await expect(table(page).locator("tbody tr").first()).toBeVisible();

  if (shots) {
    mkdirSync(shots, { recursive: true });
    for (const scheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      for (const w of [1280, 375]) {
        await page.setViewportSize({ width: w, height: 800 });
        await page.goto(app.url + "/devices?sort=otaurl&dir=asc");
        await expect(page.locator("table[data-table=devices], li.dcard").first()).toBeAttached();
        await expectNoOverflow(page, `devices at ${w}`);
        // the table scrolls sideways inside its frame: show the end, where the new columns are
        await frameScroll(page, "end", ".tablescroll"); // one page task: a list reload can replace the frame (#1656)
        await page.screenshot({ path: join(shots, `devices-cols-${w}-${scheme}.png`), fullPage: true });
      }
    }
  }
});

// Why (#1006): the Tags column is a shortcut to the Tag select: a click on a tag narrows the list to the devices
// with it, and the select says so. A tag wider than its cell is cut off and never reaches into the next cell.
test("the Tags column shows each device's tags inside its cell and a click on one filters the list", async ({ page }) => {
  await page.setExtraHTTPHeaders(adam);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(app.url + "/devices");
  await expect(page.getByRole("row").filter({ hasText: "lamp-1m" }).getByText("Online", { exact: true }).first()).toBeVisible({ timeout: 40_000 });
  await expect(table(page).locator("thead th", { hasText: "Tags" })).toBeHidden();

  await page.locator("details.colmenu > summary").first().click();
  await page.locator("details.colmenu").first().getByRole("checkbox", { name: "Tags" }).check();
  await page.locator("details.colmenu > summary").first().click();
  await expect(table(page).locator("thead th", { hasText: "Tags" })).toBeVisible();

  // every tag's box lies inside its cell, the long one cut off with the whole tag as its title
  const cell = table(page).locator("tr", { hasText: "lamp-1m" }).locator('td[data-label="Tags"]');
  await expect(cell.locator("a.tag")).toHaveCount(2);
  const inside = await cell.evaluate((td) => {
    const c = td.getBoundingClientRect();
    return [...td.querySelectorAll("a.tag")].map((a) => {
      const r = a.getBoundingClientRect();
      return r.left >= c.left - 0.5 && r.right <= c.right + 0.5 && r.top >= c.top - 0.5 && r.bottom <= c.bottom + 0.5;
    });
  });
  expect(inside).toEqual([true, true]);
  await expect(cell.locator("a.tag", { hasText: LONG_TAG })).toHaveAttribute("title", LONG_TAG);
  // a tag link is a cell link: at least the 28 px --ctl-xs target (pointer users hit it, not only see it)
  const heights = await cell.evaluate((td) => [...td.querySelectorAll("a.tag")].map((a) => a.getBoundingClientRect().height));
  expect(heights.every((h) => h >= 28)).toBe(true);
  // the box of a block link always lies in its cell, so the cut-off is pinned on the link itself: the long tag's text is
  // wider than its box and the box clips it with an ellipsis
  const cut = await cell.locator("a.tag", { hasText: LONG_TAG }).evaluate((a) => {
    const cs = getComputedStyle(a);
    return { wider: a.scrollWidth > a.clientWidth, overflowX: cs.overflowX, ellipsis: cs.textOverflow };
  });
  expect(cut).toEqual({ wider: true, overflowX: "hidden", ellipsis: "ellipsis" });
  await expectNoOverflow(page, "devices with Tags");

  if (shots) {
    mkdirSync(shots, { recursive: true });
    for (const scheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      for (const w of [1280, 375]) {
        await page.setViewportSize({ width: w, height: 800 });
        await page.goto(app.url + "/devices");
        await expect(page.locator("table[data-table=devices], li.dcard").first()).toBeAttached();
        await frameScroll(page, "end", ".tablescroll");
        await page.screenshot({ path: join(shots, `devices-tags-${w}-${scheme}.png`), fullPage: true });
      }
    }
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto(app.url + "/devices");
  }

  await cell.locator("a.tag", { hasText: "kitchen" }).click();
  await expect(page).toHaveURL(/tag=kitchen/);
  await expect(table(page).locator("tbody tr")).toHaveCount(1);
  await expect(table(page).locator("tbody tr").first()).toContainText("lamp-1m");
  await expect(page.locator("select[name=tag]")).toHaveValue("kitchen");
});
