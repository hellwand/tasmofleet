import type { Browser, Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import {
  App,
  Devenv,
  freePort,
  startApp,
  startDevenv,
  writeTasmoAdminDir,
} from "../support/stack";

// Delete a device (design v2 screen "devdelete", N2; a dialog since #1123): the device header's Delete, the phone
// menu's Delete and the row menu's Delete open a dialog with one box, "Also delete its backups", that is off;
// there is no acknowledgement. Without JavaScript the same words and box are the page /devices/{id}/delete, a plain
// form. Each test deletes its own device of this stack.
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
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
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

// deviceName is the n-th device of the stack (sorted, so every test picks its own).
function deviceName(n: number): string {
  return Object.keys(env.devices).sort()[n];
}

// openDevice opens a device's overview from the list and returns its URL.
async function openDevice(page: Page, name: string): Promise<string> {
  await page.goto(app.url + "/devices");
  await page
    .locator("table[data-table=devices] tbody")
    .getByRole("link", { name, exact: true })
    .click();
  await expect(page.locator("h1")).toHaveText(name);
  return page.url();
}

// backUp takes a manual backup of the open device (the header's Back up, a plain form).
async function backUp(page: Page) {
  await expect(
    page.getByRole("button", { name: "Back up", exact: true }),
  ).toBeEnabled({ timeout: 20_000 });
  await page.getByRole("button", { name: "Back up", exact: true }).click();
  await expect(
    page
      .locator(".toast, [role=status]")
      .filter({ hasText: /Backup/ })
      .first(),
  ).toBeVisible();
}

async function expectGone(page: Page, name: string) {
  await expect(page).toHaveURL(/\/devices\?ok=deleted$/);
  await expect(page.getByText("Device deleted.")).toBeVisible();
  await expect(
    page
      .locator("table[data-table=devices] tbody")
      .getByRole("link", { name, exact: true }),
  ).toHaveCount(0);
}

// openRowDelete opens the row menu of a device in the list and presses its Delete.
async function openRowDelete(page: Page, name: string) {
  const row = page
    .locator("table[data-table=devices] tbody tr")
    .filter({ has: page.getByRole("link", { name, exact: true }) });
  await row.locator("td.rowacts > details.rowmenu > summary").click();
  await row.locator('.rowmenu-body a.danger[href$="/delete"]').click();
}

// Why: Delete in the row menu used to navigate to a page while Restart opened a dialog; two patterns for two
// destructive actions (#1123, fails on main: the click navigates). Both open the shared dialog now, and a post
// without the box deletes the device and keeps its backups, the choice that loses nothing.
test("delete from the row menu opens a dialog, and keeps the backups unless the box is ticked", async ({
  page,
}) => {
  await page.setExtraHTTPHeaders(admin);
  const name = deviceName(0);
  await openDevice(page, name);
  await backUp(page);
  await page.goto(app.url + "/devices");
  await openRowDelete(page, name);
  await expect(page, "Delete navigated to a page instead of opening the dialog").toHaveURL(
    app.url + "/devices",
  );
  const dlg = page.locator("dialog#dlg-row[open]");
  await expect(dlg.getByRole("heading", { name: `Delete ${name}?` })).toBeVisible();
  await expect(dlg).toContainText("TasmoFleet forgets it and its history.");
  const box = dlg.getByRole("checkbox", { name: "Also delete its backups" });
  await expect(box).toBeVisible();
  await expect(box, "the box that deletes backups starts off").not.toBeChecked();
  await expect(dlg.getByRole("checkbox", { name: /I understand/ })).toHaveCount(0);
  await dlg.getByRole("button", { name: "Delete device" }).click();
  await expectGone(page, name);
  // the backup stayed: it is listed with the deleted device's name
  await page.goto(app.url + "/devices/backups");
  await expect(page.locator("body")).toContainText(name);
});

// Why: the box deletes backups for good, so a tick made for one device must never reach another, and a Restart
// opened from the same shared dialog must not carry it (a hidden option is a disabled one that posts nothing).
test("the shared dialog starts every opening unticked and offers the box to a delete only", async ({
  page,
}) => {
  await page.setExtraHTTPHeaders(admin);
  const first = deviceName(1);
  const second = deviceName(2);
  await page.goto(app.url + "/devices");
  const dlg = page.locator("dialog#dlg-row");
  await openRowDelete(page, first);
  const box = dlg.getByRole("checkbox", { name: "Also delete its backups" });
  await box.check();
  await page.keyboard.press("Escape");
  await openRowDelete(page, second);
  await expect(dlg.getByRole("heading", { name: `Delete ${second}?` })).toBeVisible();
  await expect(box, "a tick made for the first device reached the second").not.toBeChecked();
  await box.check();
  await page.keyboard.press("Escape");
  const row = page
    .locator("table[data-table=devices] tbody tr")
    .filter({ has: page.getByRole("link", { name: second, exact: true }) });
  await row.locator("td.rowacts > details.rowmenu > summary").click();
  await row.locator('.rowmenu-body a[data-dlg-kind="restart"]').click();
  await expect(dlg.getByRole("heading", { name: `Restart ${second}?` })).toBeVisible();
  await expect(dlg).toContainText("It is back in about 10 seconds; relays switch off meanwhile.");
  // by name, not by role: a hidden control has no role to look up
  const hidden = dlg.locator("input[name=backups]");
  await expect(hidden, "the Restart dialog offers the delete's box").toBeHidden();
  await expect(hidden, "a hidden box must not post").toBeDisabled();
  await expect(hidden).not.toBeChecked();
  await page.keyboard.press("Escape");
  // nothing was deleted by all this
  await expect(
    page
      .locator("table[data-table=devices] tbody")
      .getByRole("link", { name: second, exact: true }),
  ).toHaveCount(1);
});

// Why: the header's Delete (and the phone's "..." entry) is the same dialog as the list's, with the box off, and a
// ticked box deletes the backups with the device: the one choice the dialog offers must do what it says.
test("delete from the device header: the box deletes the backups too", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  const name = deviceName(3);
  await openDevice(page, name);
  await backUp(page);
  await page.getByRole("link", { name: "Delete", exact: true }).click();
  const dlg = page.locator("dialog#dlg-device-delete[open]");
  await expect(dlg.getByRole("heading", { name: `Delete ${name}?` })).toBeVisible();
  const box = dlg.getByRole("checkbox", { name: "Also delete its backups" });
  await expect(box).not.toBeChecked();
  await box.check();
  await dlg.getByRole("button", { name: "Cancel" }).click();
  await page.getByRole("link", { name: "Delete", exact: true }).click();
  await expect(box, "a tick survived closing the dialog").not.toBeChecked();
  await box.check();
  await dlg.getByRole("button", { name: "Delete device" }).click();
  await expectGone(page, name);
  await page.goto(app.url + "/devices/backups");
  await expect(page.locator("body"), "the backups of the deleted device are still listed").not.toContainText(name);
});

// Why: at 375 px Cancel and the danger button stood at different heights (A2-039); they share one control height.
test("at 375 px Cancel and Delete device are equally tall, in the dialog and on the page", async ({
  page,
}) => {
  await page.setExtraHTTPHeaders(admin);
  const name = deviceName(4);
  const deviceURL = await openDevice(page, name); // the list is a table at 1280 px
  // the page shows the box "Also delete its backups" only for a device that has one: take one, so the checks below
  // cannot be skipped by a device without a backup (#1391)
  await backUp(page);
  await page.setViewportSize({ width: 375, height: 800 });
  await page.locator(".devhd-more summary").click();
  await page.locator('.devhd-more a[data-dialog="dlg-device-delete"]').click();
  const dlg = page.locator("dialog#dlg-device-delete[open]");
  const height = async (loc: ReturnType<Page["locator"]>) => (await loc.boundingBox())!.height;
  const cancel = await height(dlg.getByRole("button", { name: "Cancel" }));
  const verb = await height(dlg.getByRole("button", { name: "Delete device" }));
  expect(verb, "the dialog's buttons differ in height").toBe(cancel);
  // the one choice that deletes data for good is a full touch target on a phone: the phone rule for a label around a checkbox (min-height --ctl-sm = 44 px) beats the 36 px of a plain .ucheck
  expect(await height(dlg.locator("label.ucheck")), "the box's row is under 44 px").toBeGreaterThanOrEqual(44);
  await page.keyboard.press("Escape");
  await page.goto(deviceURL + "/delete");
  const pageCancel = await height(page.locator(".dd-acts").getByRole("link", { name: "Cancel" }));
  const pageVerb = await height(page.locator(".dd-acts").getByRole("button", { name: "Delete device" }));
  expect(pageVerb, "the page's buttons differ in height").toBe(pageCancel);
  const pageBox = page.locator(".dd-form label.dd-also");
  await expect(pageBox, "the page offers the box once the device has a backup").toHaveCount(1);
  expect(await height(pageBox), "the page's box row is under 44 px").toBeGreaterThanOrEqual(44);
});

// Why: deleting must work without JavaScript: the row menu is a <details>, the page a plain form with the same
// words and the one box, and no acknowledgement.
test("delete works without JavaScript", async ({
  browser,
}: {
  browser: Browser;
}) => {
  const ctx = await browser.newContext({
    javaScriptEnabled: false,
    extraHTTPHeaders: admin,
  });
  const page = await ctx.newPage();
  const name = deviceName(5);
  await page.goto(app.url + "/devices");
  const row = page
    .locator("table[data-table=devices] tbody tr")
    .filter({ has: page.getByRole("link", { name, exact: true }) });
  await row.locator("td.rowacts > details.rowmenu > summary").click();
  await row.locator('.rowmenu-body a.danger[href$="/delete"]').click();
  await expect(page).toHaveURL(/\/devices\/\d+\/delete$/);
  await expect(page.locator("h1")).toHaveText(`Delete ${name}?`);
  await expect(page.getByRole("checkbox", { name: /I understand/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Delete device" }).click();
  await expect(page).toHaveURL(/\/devices\?ok=deleted$/);
  await expect(
    page
      .locator("table[data-table=devices] tbody")
      .getByRole("link", { name, exact: true }),
  ).toHaveCount(0);
  await ctx.close();
});
