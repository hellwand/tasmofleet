import { copyFileSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { seedDecodedPair } from "../support/seed";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1125): Compare found out that two backups could not be compared only after it was pressed, and answered with a
// sentence about a decoder. A backup that has no decoded copy says so on its row; its box stays enabled (Delete selected
// uses the same boxes), but while it is ticked Compare is off and the bar says why. The stack runs without a decoder, so
// the decoded copies of the good runs are stored rows (seedDecodedPair), as the decoder would have left them.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  test.setTimeout(120_000);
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
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const devices = () => Object.keys(env.devices).filter((n) => !/minimal/.test(n));

const noCopy = "Can’t be compared: it has no decoded copy";
const wasOutdated = "Can’t be compared: it was newer than the decoder when it was taken";

/**
 * prepare gives a device four runs, newest first: 0 has no decoded copy and no decode note (the real backup), 1 and 2 are
 * decoded, 3 was kept raw because the decoder was older ("decoder outdated"). It returns the device's id.
 */
async function prepare(page: Page, name: string): Promise<string> {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name, exact: true }).click();
  const id = page.url().match(/devices\/(\d+)/)![1];
  const csrf = await page.locator("input[name=csrf]").first().inputValue();
  const took = await page.request.post(`${app.url}/devices/${id}/backup`, { headers: admin, form: { csrf }, maxRedirects: 0 });
  expect(took.status(), "backup taken").toBe(303);

  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  try {
    db.exec("PRAGMA busy_timeout=5000");
    const newest = db
      .prepare(
        `SELECT device_id, kind, taken_at, fw_version, path, size, sha256, decoder_version, note FROM backups
         WHERE device_id = ? AND taken_at = (SELECT MAX(taken_at) FROM backups WHERE device_id = ?)`,
      )
      .all(Number(id), Number(id)) as { device_id: number; kind: string; taken_at: number; fw_version: string; path: string; size: number; sha256: string; decoder_version: string; note: string }[];
    expect(newest.length, "the real backup is in the database").toBeGreaterThan(0);
    const insert = db.prepare(
      `INSERT INTO backups (device_id, kind, taken_at, fw_version, path, size, sha256, decoder_version, note) VALUES (?,?,?,?,?,?,?,?,?)`,
    );
    const day = 24 * 3600 * 1000;
    for (let i = 1; i <= 3; i++) {
      for (const b of newest) {
        const path = b.path.replace(/(\.[a-z]+)$/, `-cmp${i}$1`);
        copyFileSync(join(app.dataDir, b.path), join(app.dataDir, path));
        insert.run(b.device_id, b.kind, b.taken_at - i * day, b.fw_version, path, b.size, b.sha256, b.decoder_version, i === 3 && b.kind === "dmp" ? "decoder outdated" : b.note);
      }
    }
  } finally {
    db.close();
  }
  await seedDecodedPair(app, Number(id), [1, 2]);
  return id;
}

const rowsOf = (page: Page) => page.locator(".bk-row:not(.is-failed)");
const box = (page: Page, i: number) => rowsOf(page).nth(i).getByRole("checkbox");
const compareBtn = (page: Page) => page.locator("[data-needs-pair]");

test("a backup that cannot be compared keeps Delete selected and switches Compare off with its reason; a pair that can opens the diff", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await prepare(page, devices()[0]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  await expect(rowsOf(page)).toHaveCount(4);

  // the row says it before anything is ticked: on the row (the list holds backups that can be compared, so a plain
  // absence differs from them and is not left to the closed Details fold)
  await expect(box(page, 0)).toBeEnabled();
  await expect(box(page, 0)).toHaveAttribute("data-no-compare", noCopy);
  await expect(rowsOf(page).nth(0).locator(".bk-nocmp"), "a backup with no decoded copy says why on its row").toHaveText(noCopy);
  await expect(box(page, 1)).not.toHaveAttribute("data-no-compare", /.*/);
  await expect(box(page, 2)).not.toHaveAttribute("data-no-compare", /.*/);
  await expect(box(page, 3)).toBeEnabled();
  await expect(rowsOf(page).nth(3).locator(".bk-nocmp"), "a backup kept raw says why on its row").toHaveText(wasOutdated);

  // a backup that cannot be compared and a good one: Compare is off, the reason is in the bar, Delete selected works
  await box(page, 0).check();
  await box(page, 1).check();
  await expect(compareBtn(page)).toBeVisible();
  await expect(compareBtn(page)).toBeDisabled();
  await expect(compareBtn(page)).toHaveAttribute("aria-describedby", "bk-compare-note");
  await expect(page.locator("#bk-compare-note")).toHaveText(noCopy);
  await expect(page.getByRole("button", { name: "Delete selected" })).toBeEnabled();

  // the other kind of mark names its own reason
  await box(page, 0).uncheck();
  await box(page, 3).check();
  await expect(compareBtn(page)).toBeDisabled();
  await expect(page.locator("#bk-compare-note")).toHaveText(wasOutdated);

  // two good ones: Compare is on and the diff is a table of what differs
  await box(page, 3).uncheck();
  await box(page, 2).check();
  await expect(compareBtn(page)).toBeEnabled();
  await expect(page.locator("#bk-compare-note")).toBeHidden();
  await compareBtn(page).click();
  await expect(page).toHaveURL(/\/backups\/diff\?/);
  const changed = page.locator(".diff-row.is-changed");
  await expect(changed.first()).toBeVisible();
  const n = await changed.count();
  expect(n, "sleep, ledstate and seed_run differ between the two seeded copies").toBe(3);
  await expect(page.locator(".diff-row:not(.is-changed)"), "without Show all only the changes are listed").toHaveCount(0);
  await page.locator(".cmp-all input").check();
  await expect(page).toHaveURL(/all=1/);
  await expect(page.locator(".diff-row:not(.is-changed)").first(), "Show all adds the settings that match").toBeVisible();
});

test("Enter cannot send a selection that Compare refuses", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await prepare(page, devices()[1]);
  const here = `${app.url}/devices/${id}/backups`;
  await page.goto(here);
  // one ticked backup: Compare is hidden and off, and Enter must not open a comparison of one id (a 404)
  await box(page, 1).check();
  await expect(compareBtn(page)).toBeDisabled();
  await box(page, 1).press("Enter");
  await page.waitForTimeout(500); // a navigation, if one were sent, starts at once
  expect(page.url(), "Enter stays on the page").toBe(here);
  // three ticked: Compare is not offered and stays off too
  await box(page, 0).check();
  await box(page, 2).check();
  await expect(compareBtn(page)).toBeHidden();
  await expect(compareBtn(page)).toBeDisabled();
  await box(page, 2).press("Enter");
  await page.waitForTimeout(500);
  expect(page.url()).toBe(here);
});

test("coming back to the tab with boxes ticked gives the bar its state", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await prepare(page, devices()[2]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  await box(page, 0).check();
  await box(page, 1).check();
  await expect(compareBtn(page)).toBeDisabled();
  await page.getByRole("button", { name: "Delete selected" }).click(); // the confirmation page, Back leaves it
  await expect(page).toHaveURL(/\/backups\/delete\?/);
  await page.goBack();
  await expect(box(page, 0), "the browser restores the ticks").toBeChecked();
  await expect(compareBtn(page)).toBeVisible();
  await expect(compareBtn(page), "the bar is worked out again, not left as the browser restored it").toBeDisabled();
  await expect(page.locator("#bk-compare-note")).toHaveText(noCopy);
});

test("on a phone the reason sits on the row and the page does not scroll sideways", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 375, height: 800 });
  const id = await prepare(page, devices()[3]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  const row = rowsOf(page).nth(3);
  await expect(row.locator(".bk-nocmp")).toBeVisible();
  const r = (await row.boundingBox())!;
  expect(r.x + r.width, "the row stays inside the window").toBeLessThanOrEqual(375);
  await box(page, 3).check();
  await box(page, 1).check();
  await expect(page.locator("#bk-compare-note")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "no sideways scroll").toBe(true);
});
