import { join } from "node:path";
import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1198): Device backups narrows its table by the device list's own bar (search, Chip, Tag) as well as by the status
// chips, and "Back up selected" must act on what the person chose, not on what the current page happens to show. A group of
// devices ("basement") is picked under one filter and backed up from another, and a long list is taken whole.
let app: App;
let env: Devenv;
const BASEMENT = 5; // devices tagged only "basement"
const EXTRA = 26; // devices tagged only "extra": one more than a page of 25

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
  // more devices than a page holds, in two groups the tests filter by (nothing is polled at a closed port)
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  try {
    db.exec("PRAGMA busy_timeout=5000");
    const add = db.prepare("INSERT INTO devices (name, address, port, tags, created_at, updated_at) VALUES (?, '127.0.0.1', ?, ?, ?, ?)");
    const now = Date.now();
    for (let i = 0; i < BASEMENT + EXTRA; i++) {
      const group = i < BASEMENT ? "basement" : "extra";
      add.run(`bk-fill-${String(i).padStart(2, "0")}`, 1 + i, JSON.stringify([group]), now, now);
    }
  } finally {
    db.close();
  }
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const boxes = (page: import("@playwright/test").Page) => page.locator(".bk-table tbody input[name=id]");
const line = (page: import("@playwright/test").Page) => page.locator(".bk-selline [data-select-n]");
const bar = (page: import("@playwright/test").Page) => page.locator(".bk-search");

test("a selection survives a change of the filter, and the devices the filter hides are backed up with it (#1198)", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + `/devices/backups?filter=all&tag=basement`);
  await expect(boxes(page)).toHaveCount(BASEMENT);
  await expect(page.locator(".dv-chips .chip", { hasText: "All" }).locator(".chip-n")).toHaveText(String(BASEMENT));
  await boxes(page).nth(0).check();
  await boxes(page).nth(1).check();
  await expect(line(page)).toHaveText("2 selected");
  await expect(page.getByRole("button", { name: "Back up selected (2)" })).toBeEnabled();

  // the Tag select of the shared bar: another group, so both ticked devices drop out of the list
  await bar(page).locator("select[name=tag]").selectOption("extra");
  await expect(page).toHaveURL(/tag=extra/);
  await expect(boxes(page)).toHaveCount(25);
  await expect(boxes(page).first()).not.toBeChecked();
  await expect(line(page)).toHaveText("2 selected (2 hidden by the filter)");
  await boxes(page).nth(0).check();
  await expect(line(page)).toHaveText("3 selected (2 hidden by the filter)");

  // a filter that matches nothing draws no table, and the kept selection must still show, post and clear (#1198)
  await bar(page).locator("input[name=q]").fill("no-device-is-called-this");
  await bar(page).locator("input[name=q]").press("Enter");
  await expect(page).toHaveURL(/q=no-device-is-called-this/);
  await expect(boxes(page)).toHaveCount(0);
  await expect(line(page)).toHaveText("3 selected (3 hidden by the filter)");
  await expect(page.getByRole("button", { name: "Back up selected (3)" })).toBeEnabled();
  await expect(page.getByRole("button", { name: "Clear selection" })).toBeVisible();
  await bar(page).locator("input[name=q]").fill("");
  await bar(page).locator("input[name=q]").press("Enter");
  await expect(boxes(page)).toHaveCount(25);
  await expect(line(page)).toHaveText("3 selected (2 hidden by the filter)");

  // Back up selected posts the hidden two as well: the scope page names all three
  await page.getByRole("button", { name: "Back up selected (3)" }).click();
  await expect(page).toHaveURL(/\/devices\/bulk\/backup/);
  const body = await page.locator("main").innerText();
  for (const name of ["bk-fill-00", "bk-fill-01", "bk-fill-05"]) expect(body, `${name} is on the scope page`).toContain(name);
  expect(body, "a device that was not selected is not").not.toContain("bk-fill-02");

  // the selection ended with the submit: the page comes back with no ticks
  await page.goBack();
  await expect(line(page)).toBeHidden();
  await expect(page.getByRole("button", { name: "Back up selected" })).toBeDisabled();
});

test("Select all filtered takes the pages that are not shown, and Clear selection ends it (#1198)", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + `/devices/backups?filter=all&tag=extra`);
  await expect(boxes(page)).toHaveCount(25);
  await expect(page.getByRole("button", { name: /Select all \d+ filtered/ })).toBeHidden();
  await page.locator("input[data-select-all]").check();
  await expect(line(page)).toHaveText("25 selected");
  const all = page.getByRole("button", { name: `Select all ${EXTRA} filtered` });
  await expect(all).toBeVisible();
  await all.click();
  await expect(line(page)).toHaveText(`${EXTRA} selected`);
  await expect(page.getByRole("button", { name: `Back up selected (${EXTRA})` })).toBeEnabled();
  await expect(all).toBeHidden();

  // page 2 has the last device, ticked; the selection is the same after a page turn and after a reload
  await page.getByRole("link", { name: /next/i }).first().click();
  await expect(page).toHaveURL(/page=2/);
  await expect(boxes(page)).toHaveCount(EXTRA - 25);
  await expect(boxes(page).first()).toBeChecked();
  await expect(line(page)).toHaveText(`${EXTRA} selected`);
  await page.reload();
  await expect(line(page)).toHaveText(`${EXTRA} selected`);

  await page.getByRole("button", { name: "Clear selection" }).click();
  await expect(boxes(page).first()).not.toBeChecked();
  await expect(line(page)).toBeHidden();
  await expect(page.getByRole("button", { name: "Back up selected" })).toBeDisabled();
});

test("the search narrows the list and typing in the bar does not make the schedule form unsaved (#1198)", async ({ page }) => {
  test.setTimeout(60_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + `/devices/backups?filter=all`);
  const q = bar(page).locator("input[name=q]");
  await q.fill("bk-fill-0");
  await expect(page.locator("form#sysform [data-sys-bar]"), "a filter control is no edit of the schedule").toBeHidden();
  await q.press("Enter");
  await expect(page).toHaveURL(/q=bk-fill-0/);
  await expect(boxes(page)).toHaveCount(10);
  await expect(page.locator(".dv-chips .chip", { hasText: "All" }).locator(".chip-n")).toHaveText("10");
  // every link of the card keeps the search
  const hrefs = await page.locator("#card-devices a[href*='/devices/backups?']").evaluateAll((as) => as.map((a) => a.getAttribute("href")!));
  expect(hrefs.length).toBeGreaterThan(5);
  for (const h of hrefs) expect(h, h).toContain("q=bk-fill-0");
  await expect(page.locator("form#sysform [data-sys-bar]")).toBeHidden();
});

test("the device list keeps its filter bar: search, Chip, Tag and Sort in the Filters fold (#1198)", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + `/devices?tag=basement`);
  const form = page.locator("form.dv-tools");
  await expect(form.locator("input[name=q]")).toBeVisible();
  for (const name of ["family", "tag", "sort"]) await expect(form.locator(`select[name=${name}]`)).toHaveCount(1);
  await expect(form.locator("select[name=tag]")).toHaveValue("basement");
  await expect(form.locator(".dv-filters > summary")).toHaveText("Filters (1)");
  await expect(form.locator(".dv-chips .chip").first()).toBeVisible();
  await expect(page.locator("table.devtable tbody tr")).toHaveCount(BASEMENT);
});
