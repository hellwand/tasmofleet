import { copyFileSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1124, #1196): a backup row was date, a long system sentence, a file name and four equal buttons, and on a
// phone it was about 170 px tall; every failed attempt offered Retry. A row is now the date, one short line and two
// actions (Download, Restore…), with Keep forever and Delete… in a row menu; only the device's latest failed
// attempt can be retried, an older one is Superseded.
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

/** devices are the simulated devices a backup can be taken of (the minimal-firmware one refuses it). */
const devices = () => Object.keys(env.devices).filter((n) => !/minimal/.test(n));

/** openDevice goes to the device's page and returns its id. */
async function openDevice(page: Page, name: string): Promise<string> {
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name, exact: true }).click();
  return page.url().match(/devices\/(\d+)/)![1];
}

/** takeBackup takes one real backup of the device (a dump with a firmware version and a size). */
async function takeBackup(page: Page, id: string) {
  const csrf = await page.locator("input[name=csrf]").first().inputValue();
  const took = await page.request.post(`${app.url}/devices/${id}/backup`, { headers: admin, form: { csrf }, maxRedirects: 0 });
  expect(took.status(), "backup taken").toBe(303);
}

/** seed adds older copies of the newest backup (own files each) and failed attempts at the given offsets from it. */
async function seed(id: string, copies: number, failuresMs: number[]) {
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
    for (let i = 1; i <= copies; i++) {
      for (const b of newest) {
        const path = b.path.replace(/(\.[a-z]+)$/, `-pad${i}$1`);
        copyFileSync(join(app.dataDir, b.path), join(app.dataDir, path));
        insert.run(b.device_id, b.kind, b.taken_at - i * day, b.fw_version, path, b.size, b.sha256, b.decoder_version, b.note);
      }
    }
    const attempt = db.prepare("INSERT INTO backup_attempts (device_id, at, kind, ref, fw_version, reason) VALUES (?,?,?,?,?,?)");
    failuresMs.forEach((off, i) => attempt.run(Number(id), newest[0].taken_at + off, "manual", "", newest[0].fw_version, `Failure number ${i + 1}.`));
  } finally {
    db.close();
  }
}

test("a backup row is at most 100 px tall on a phone, with two actions and a row menu", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize({ width: 375, height: 800 });
  const id = await openDevice(page, devices()[0]);
  await takeBackup(page, id);
  await seed(id, 3, []);
  await page.goto(`${app.url}/devices/${id}/backups`);

  const rows = page.locator(".bk-row:not(.is-failed)");
  await expect(rows).toHaveCount(4);
  await expect(page.locator(".bk-more[open]"), "every fold is closed").toHaveCount(0);
  for (const row of await rows.all()) {
    const box = (await row.boundingBox())!;
    expect(box.height, "a backup row on a phone").toBeLessThanOrEqual(100);
    // two actions in the row, and the menu button
    await expect(row.locator(".bk-acts > a.btn, .bk-acts > button.btn")).toHaveCount(2);
    await expect(row.getByRole("link", { name: "Download" })).toBeVisible();
    await expect(row.getByRole("link", { name: "Restore…" })).toBeVisible();
    await expect(row.locator(".bk-acts > details.rowmenu > summary")).toBeVisible();
    await expect(row.locator(".bk-file"), "the file name is no line of the row").toHaveCount(0);
    // the fold's summary is the row's text block and a 44 px target on a phone (the project's rule for every control)
    const summary = (await row.locator(".bk-more > summary").boundingBox())!;
    expect(summary.height, "the Details summary is a 44 px target").toBeGreaterThanOrEqual(44);
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), "no sideways scroll").toBe(true);
  await expect(page.getByRole("button", { name: "Back up now" }), "Back up is in the header only").toHaveCount(0);
  await expect(page.locator(".bk-retention")).toContainText("Keeps the last 10 backups, everything from the last 30 days, and backups you keep forever.");
});

test("Keep forever in the row menu marks the backup Kept, and the menu then releases it", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await openDevice(page, devices()[1]);
  await takeBackup(page, id);
  await page.goto(`${app.url}/devices/${id}/backups`);
  const row = page.locator(".bk-row").first();
  await expect(row.locator(".bdg", { hasText: "Kept" })).toHaveCount(0);
  await row.locator("details.rowmenu > summary").click();
  await expect(row.getByRole("link", { name: "Delete…" }), "Delete… sits in the menu").toBeVisible();
  await row.getByRole("button", { name: "Keep forever" }).click();
  await expect(page.getByText("Backup kept: the retention never prunes it.")).toBeVisible();
  const kept = page.locator(".bk-row").first();
  await expect(kept.locator(".bdg", { hasText: "Kept" })).toBeVisible();
  await kept.locator("details.rowmenu > summary").click();
  await expect(kept.getByRole("button", { name: "Stop keeping forever" })).toBeVisible();
  await kept.getByRole("button", { name: "Stop keeping forever" }).click();
  await expect(page.locator(".bk-row").first().locator(".bdg", { hasText: "Kept" })).toHaveCount(0);
});

test("only the latest failed attempt has Retry; an older one is Superseded", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await openDevice(page, devices()[2]);
  await takeBackup(page, id);
  // failure 1 is older than the backup, failure 2 is newer than it
  await seed(id, 0, [-60_000, 60_000]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  const failed = page.locator(".bk-row.is-failed");
  await expect(failed).toHaveCount(2);
  await expect(failed.first(), "the latest attempt is the top row").toContainText("Failure number 2.");
  await expect(failed.first().getByRole("button", { name: "Retry" })).toBeVisible();
  await expect(failed.first().locator(".bdg", { hasText: "Failed" })).toBeVisible();
  await expect(failed.last()).toHaveClass(/is-superseded/);
  await expect(failed.last().locator(".bdg", { hasText: "Superseded" })).toBeVisible();
  await expect(failed.last(), "the reason stays readable").toContainText("Failure number 1.");
  await expect(failed.last().getByRole("button", { name: "Retry" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Retry" })).toHaveCount(1);
});

// Why (#1717): a failed attempt could not be removed from the list. It goes alone from its menu and together with
// backups from the selection bar; it can be ticked but never compared, and the bar says why.
test("failed attempts can be deleted from the menu and with Delete selected", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await openDevice(page, devices()[4]);
  await takeBackup(page, id);
  await seed(id, 1, [-60_000, 60_000, 120_000]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  const failed = page.locator(".bk-row.is-failed");
  const before = await page.locator(".bk-row").count();
  const failedBefore = await failed.count();

  await failed.first().locator("details.rowmenu > summary").click();
  await failed.first().getByRole("link", { name: "Delete…" }).click();
  const dlg = page.locator("dialog#dlg-bkdel");
  await expect(dlg).toContainText("Delete this failed attempt?");
  await expect(dlg).toContainText("The audit log keeps the failure.");
  await dlg.getByRole("button", { name: "Delete entry" }).click();
  await expect(page.getByText("1 failed attempt deleted.")).toBeVisible();
  await expect(failed).toHaveCount(failedBefore - 1);

  await failed.first().getByRole("checkbox").check();
  await page.locator(".bk-row:not(.is-failed)").last().getByRole("checkbox").check();
  const bar = page.locator("[data-bulkbar]");
  await expect(bar.locator("#bk-compare-note")).toContainText("Can’t be compared: a failed attempt has no settings");
  await expect(bar.getByRole("button", { name: "Compare" })).toBeDisabled();
  await bar.getByRole("button", { name: "Delete selected" }).click();
  await expect(page.getByRole("heading", { name: "Delete 1 backup and 1 failed attempt?" })).toBeVisible();
  await page.getByRole("button", { name: "Delete 1 backup and 1 failed attempt" }).click();
  await expect(page.getByText("1 backup and 1 failed attempt deleted.")).toBeVisible();
  await expect(page.locator(".bk-row")).toHaveCount(before - 3);

  // on a phone the menu button sits at the left: the panel must open inside the screen
  await page.setViewportSize({ width: 375, height: 800 });
  const settled = page.locator(".bk-row.is-superseded").first();
  await settled.locator("details.rowmenu > summary").click();
  const box = await settled.locator(".rowmenu-body").boundingBox();
  expect(box!.x).toBeGreaterThanOrEqual(0);
  expect(box!.x + box!.width).toBeLessThanOrEqual(375);
  await page.keyboard.press("Escape");
  await page.setViewportSize({ width: 1280, height: 800 });

  // what a newer backup settled goes with Prune now
  await page.getByRole("link", { name: "Prune now…" }).click();
  await page.locator("dialog#dlg-prune").getByRole("button", { name: /^Prune / }).click();
  await expect(page.locator(".bk-row.is-superseded")).toHaveCount(0);
});

test("the header's Back up answers on the Backups tab, which has no Back up of its own", async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  await page.setViewportSize({ width: 1280, height: 800 });
  const id = await openDevice(page, devices()[3]);
  await page.goto(`${app.url}/devices/${id}/backups`);
  await expect(page.getByText("No backups yet")).toBeVisible();
  await expect(page.getByText("Use Back up above to get a restore point.")).toBeVisible();
  await page.getByRole("button", { name: "Back up", exact: true }).click();
  await expect(page.getByText(/Backup taken/).first()).toBeVisible({ timeout: 30_000 });
  await expect(page.locator(".bk-row")).toHaveCount(1);
});
