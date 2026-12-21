import { mkdirSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { expectLayout, expectNoOverflow, expectTableGuards } from "../support/layout";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1341): a second location is worth having only when the list can be narrowed to it and a device says where it is.
// The Edit page sets it; the column, the filter, the device header and Device backups must follow. Nobody with one
// location may see any of it. UX_SHOTS=<dir> keeps screenshots (1280 and 375, light and dark).
const shots = process.env.UX_SHOTS;
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const moved = "lamp-1m";
const stays = "plug-4m";
const place = "Garden shed behind the old orchard"; // longer than its column, so the cell must cut it off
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

const row = (page: Page, name: string) => page.locator('table[data-table="devices"] tbody tr').filter({ has: page.getByRole("link", { name, exact: true }) });
const pick = (page: Page) => page.getByRole("combobox", { name: "Location" });

async function shoot(page: Page, name: string) {
  if (!shots) return;
  mkdirSync(shots, { recursive: true });
  const size = page.viewportSize()!;
  for (const [width, height] of [
    [1280, 900],
    [375, 812],
  ])
    for (const colorScheme of ["light", "dark"] as const) {
      await page.setViewportSize({ width, height });
      await page.emulateMedia({ colorScheme });
      await page.waitForTimeout(400);
      await page.screenshot({ path: join(shots, `${name}-${width}-${colorScheme}.png`), fullPage: true });
    }
  await page.setViewportSize(size);
  await page.emulateMedia({ colorScheme: "light" });
}

test("with one location there is no filter, no header entry and no field", async ({ page }) => {
  await page.goto(app.url + "/devices");
  await expect(row(page, moved)).toBeVisible();
  await expect(pick(page)).toHaveCount(0);
  const href = (await page.getByRole("link", { name: moved, exact: true }).first().getAttribute("href"))!;
  await page.goto(app.url + href);
  await expect(page.locator(".devhd-loc")).toHaveCount(0);
  await page.goto(app.url + href + "/edit");
  await expect(page.getByRole("combobox", { name: "Environment" })).toBeVisible();
  await expect(pick(page)).toHaveCount(0);
  await page.goto(app.url + "/");
  await expect(page.locator(".health-bar")).toBeVisible();
  await expect(page.locator(".dash-locs"), "one location: the tiles above say it all").toHaveCount(0);
});

test("a device moved on the Edit page shows its location in the header, the column and the filter", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices/locations");
  await page.locator(".loc-add input[name=name]").fill(place);
  await Promise.all([page.waitForURL(/ok=location-added/), page.getByRole("button", { name: "Add location" }).click()]);

  await page.goto(app.url + "/devices");
  const href = (await page.getByRole("link", { name: moved, exact: true }).first().getAttribute("href"))!;
  await page.goto(app.url + href + "/edit");
  await shoot(page, "edit");
  await pick(page).selectOption({ label: place });
  await Promise.all([page.waitForURL((u) => !u.pathname.endsWith("/edit")), page.getByRole("button", { name: "Save changes" }).click()]);

  const loc = page.locator(".devhd-loc");
  await expect(loc).toHaveText("Location: " + place);
  await expectNoOverflow(page, "device header with a location");
  await shoot(page, "header");
  await loc.getByRole("link").click();
  await expect(page).toHaveURL(/\/devices\?location=\d+$/);
  await expect(page.locator('table[data-table="devices"] tbody tr')).toHaveCount(1);
  await expect(row(page, moved)).toBeVisible();

  // the select narrows and clears; the empty filter keeps no parameter that narrows
  await Promise.all([page.waitForURL((u) => !/location=\d/.test(u.search)), pick(page).selectOption("")]);
  await expect(row(page, stays)).toBeVisible();

  // the column is off until it is chosen
  const head = page.locator('table[data-table="devices"] thead th', { hasText: "Location" });
  await expect(head).toBeHidden();
  await page.locator("details.colmenu > summary").first().click();
  await page.locator("details.colmenu").first().getByRole("checkbox", { name: "Location" }).check();
  await page.keyboard.press("Escape");
  await expect(head).toBeVisible();
  const cell = row(page, moved).locator('td[data-label="Location"]');
  await expect(cell.getByRole("link")).toHaveText(place);
  const fit = await cell.evaluate((td) => ({ cell: td.getBoundingClientRect().right, next: td.nextElementSibling!.getBoundingClientRect().left, clip: getComputedStyle(td).overflow }));
  expect(fit.clip, "a long name is cut off by its cell").not.toBe("visible");
  for (const width of [1280, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    await page.reload();
    await expect(head).toBeVisible();
    await expectLayout(page, `devices with the Location column at ${width}`);
    await expectTableGuards(page, `devices with the Location column at ${width}`);
    // the last of the 18 cells is still pinned to the right edge
    const pinned = await page.evaluate(() => {
      const f = document.querySelector(".tablescroll")!.getBoundingClientRect();
      const a = document.querySelector('table[data-table="devices"] tbody tr')!.lastElementChild!;
      return { position: getComputedStyle(a).position, gap: Math.abs(f.right - a.getBoundingClientRect().right) };
    });
    expect(pinned.position).toBe("sticky");
    expect(pinned.gap).toBeLessThanOrEqual(2);
  }
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.reload();
  await shoot(page, "list");
  await cell.getByRole("link").click();
  await expect(page).toHaveURL(/location=\d+/);
  await expect(page.locator('table[data-table="devices"] tbody tr')).toHaveCount(1);
});

test("on a phone the Location select is in the Filters fold, which counts it, and Device backups has it too", async ({ page }) => {
  await page.goto(app.url + "/devices");
  const id = await pick(page).locator("option", { hasText: place }).getAttribute("value");
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto(app.url + "/devices?location=" + id);
  const summary = page.locator(".dv-filters > summary");
  await expect(summary).toHaveText("Filters (1)");
  await summary.click();
  await expect(pick(page)).toHaveValue(id!);
  await expectNoOverflow(page, "devices at 375 with the Location filter");
  await shoot(page, "filters-fold");
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices/backups?filter=all&location=" + id);
  await expect(pick(page)).toHaveValue(id!);
  await expect(page.getByRole("link", { name: moved, exact: true }).first()).toBeVisible();
  await expect(page.getByRole("link", { name: stays, exact: true })).toHaveCount(0);
  await expectNoOverflow(page, "Device backups with the Location filter");
  await shoot(page, "backups");
});

// Why (#1732): "what is where, and what of it is down" is the question a second place raises. Group by puts each location
// in a block under its heading, the home base first; a heading folds its block away and the fold survives the list's
// live reloads; the Location column goes while grouped (the heading says it) and is back in the person's layout after.
test("Group by location puts each location under a heading that folds it away", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices");
  const locOn = await page.locator('table[data-table="devices"] thead th.c-loc').isVisible();
  const group = page.getByRole("combobox", { name: "Group by" });
  await Promise.all([page.waitForURL(/group=location/), group.selectOption("location")]);
  const table = page.locator('table[data-table="devices"]');
  const heads = table.locator("tr.grp .grp-btn");
  await expect(heads).toHaveCount(2);
  await expect(heads.first()).toContainText("Home base");
  await expect(heads.last()).toContainText(place);
  await expect(heads.last()).toContainText("1 device");
  await expect(table.locator("thead th.c-loc")).toBeHidden();
  await expectNoOverflow(page, "devices grouped by location");
  await shoot(page, "grouped");

  const shed = heads.last();
  await shed.click();
  await expect(shed).toHaveAttribute("aria-expanded", "false");
  await expect(row(page, moved)).toBeHidden();
  await page.reload();
  await expect(table.locator("tr.grp .grp-btn").last()).toHaveAttribute("aria-expanded", "false");
  await expect(row(page, moved)).toBeHidden();
  // The list's own live reload brings every block open and its headings disabled: both are put right in the swap's own
  // task, before the settle, or the block flashes open and the heading loses the focus (#1759).
  const swapped = await page.evaluate(
    () =>
      new Promise<{ rows: number; open: number; disabled: number }>((done) => {
        document.addEventListener("htmx:afterSwap", function seen(e) {
          if ((e.target as Element).id !== "devtable") return;
          document.removeEventListener("htmx:afterSwap", seen);
          const last = [...document.querySelectorAll("table[data-table=devices] .grp-btn")].at(-1)!.getAttribute("data-grp")!;
          const rows = [...document.querySelectorAll<HTMLElement>(`[data-grp-row="${last}"]`)];
          done({ rows: rows.length, open: rows.filter((r) => !r.hidden).length, disabled: document.querySelectorAll(".grp-btn:disabled").length });
        });
        // @ts-expect-error htmx is a page global
        window.htmx.trigger("#devtable", "sse:resync");
      }),
  );
  expect(swapped.rows, "the folded block has rows").toBeGreaterThan(0);
  expect(swapped, "right after the swap of a live reload").toMatchObject({ open: 0, disabled: 0 });
  // A folded device is not selected: Select all leaves it out, and folding a block unticks what is in it, in the
  // table and in the phone cards, so a bulk action never reaches a device nobody sees.
  await table.locator("thead [data-select-all]").check();
  const shedCard = page.locator(`li.dcard input[name="id"][aria-label="Select ${moved}"]`);
  const shedBox = table.locator(`input[name="id"][aria-label="Select ${moved}"]`);
  await expect(shedCard).not.toBeChecked();
  await expect(shedBox).not.toBeChecked();
  await table.locator("tr.grp .grp-btn").last().click();
  await expect(row(page, moved)).toBeVisible();
  await shedBox.check();
  await table.locator("tr.grp .grp-btn").last().click();
  await expect(shedCard).not.toBeChecked();
  await expect(shedBox).not.toBeChecked();
  await table.locator("thead [data-select-all]").uncheck();
  await table.locator("tr.grp .grp-btn").last().click();
  await expect(row(page, moved)).toBeVisible();

  // Switching another column while grouped neither draws Location nor changes the person's own choice for it.
  const menu = page.locator("details.colmenu").first();
  await menu.locator(":scope > summary").click();
  await menu.locator('[data-colid="uptime"]').uncheck();
  await expect(table.locator("thead th.c-loc")).toBeHidden();
  await menu.locator('[data-colid="uptime"]').check();
  await expect(table.locator("thead th.c-loc")).toBeHidden();
  await menu.locator(":scope > summary").click();

  await page.setViewportSize({ width: 375, height: 812 });
  const cardHeads = page.locator(".dcard-list > .grp-li .grp-btn");
  await expect(cardHeads).toHaveCount(2);
  await expectNoOverflow(page, "phone cards grouped by location");
  if (shots) {
    await page.locator(".dcard-list > .grp-li").last().scrollIntoViewIfNeeded();
    await page.screenshot({ path: join(shots, "grouped-375-view.png") });
    await page.setViewportSize({ width: 1280, height: 900 });
    await table.locator("tr.grp").last().scrollIntoViewIfNeeded();
    await page.screenshot({ path: join(shots, "grouped-1280-view.png") });
    await page.setViewportSize({ width: 375, height: 812 });
  }

  await page.setViewportSize({ width: 1280, height: 900 });
  await page.locator(".dv-filters").evaluate((d) => ((d as HTMLDetailsElement).open = true));
  await Promise.all([page.waitForURL((u) => !/group=location/.test(u.search)), group.selectOption("")]);
  await expect(table.locator("tr.grp")).toHaveCount(0);
  await page.reload();
  await expect(table.locator("thead th.c-loc")).toBeVisible({ visible: locOn });
});

// Why (#1343): the dashboard answers "is everything fine out there" per place, and a click must land on that place's devices.
test("the dashboard has a tile per location that opens its devices", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  // the device talks to another broker than its location expects: a warning with a reason (#1768)
  await page.goto(app.url + "/devices/locations");
  await page.getByRole("link", { name: "Edit " + place }).click();
  await page.getByLabel("Broker host").fill("mqtt.shed.example");
  await Promise.all([page.waitForURL(/ok=/), page.getByRole("button", { name: "Save changes" }).click()]);
  await page.goto(app.url + "/");
  const tiles = page.locator(".dash-locs .stat-tile");
  await expect(tiles).toHaveCount(2);
  await expect(tiles.first().locator(".stat-label"), "the home base first").toHaveText("Home base");
  const tile = tiles.filter({ hasText: place });
  await expect(tile.locator(".stat-value")).toHaveText("Warning");
  await expect(tile.locator(".stat-hint")).toContainText("1 differs from the location");
  for (const width of [1280, 768, 375, 320]) {
    await page.setViewportSize({ width, height: 900 });
    await expectNoOverflow(page, `dashboard with locations at ${width}`);
  }
  await page.setViewportSize({ width: 1280, height: 900 });
  await shoot(page, "dashboard");
  await tile.click();
  await expect(page).toHaveURL(/\/devices\?location=\d+&chip=raised$/);
  await expect(page.locator('table[data-table="devices"] tbody tr')).toHaveCount(1);
  await expect(row(page, moved)).toContainText("Off location");
  await expect(page.locator(".dv-chips").getByRole("link", { name: /Critical or warning/ }), "the narrowed list says why it is short").toBeVisible();
  for (const width of [1280, 1024]) {
    await page.setViewportSize({ width, height: 900 });
    await expectNoOverflow(page, `the devices a tile counts at ${width}`); // not expectLayout: with one row it opens the row menu by script, before tables.js places it
    await expectTableGuards(page, `the devices a tile counts at ${width}`);
  }
  await shoot(page, "raised");
});
