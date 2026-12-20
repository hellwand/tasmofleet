import { join } from "node:path";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, startApp } from "../support/stack";

// The Locations page, the last Devices tab (#1341): the list with device counts, Add, Rename and Delete through
// dialogs, and the refusals. A location is TasmoFleet's own record, so no device (and no devenv) is needed; the
// refused delete places a device with a direct database write, as the other specs seed what the UI cannot.
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const olivia = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
let app: App;

test.beforeAll(async () => {
  test.setTimeout(120_000);
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
    },
  });
});
test.afterAll(async () => {
  await app?.stop();
});
test.beforeEach(async ({ page }) => {
  await page.setExtraHTTPHeaders(adam);
});

const row = (page: import("@playwright/test").Page, name: string) => page.locator(".loc-list .urow", { has: page.getByText(name, { exact: true }) });

async function addLocation(page: import("@playwright/test").Page, name: string) {
  await page.goto(app.url + "/devices/locations");
  await page.locator(".loc-add").locator("input[name=name]").fill(name);
  await page.getByRole("button", { name: "Add location" }).click();
  await expect(row(page, name)).toContainText("No devices");
}

// placeDevice puts a new device into a location with a direct database write.
async function placeDevice(location: string, deviceID: number, mac: string) {
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  try {
    db.exec("PRAGMA busy_timeout=5000");
    const id = (db.prepare("SELECT id FROM locations WHERE name = ?").get(location) as { id: number }).id;
    const now = Date.now();
    db.prepare(
      "INSERT INTO devices (id, name, address, port, mac, created_at, updated_at, location_id) VALUES (?, ?, ?, 80, ?, ?, ?, ?)",
    ).run(deviceID, `Device ${deviceID}`, `127.0.0.${deviceID % 250}`, mac, now, now, id);
  } finally {
    db.close();
  }
}

// Why: the page is how an admin creates the second location, renames it and removes one nobody uses. Each step goes
// through the dialogs a person uses, ends in a redirect with a flash (a refresh never repeats the write), and the
// destructive Delete opens on Cancel like every other destructive dialog.
test("create, rename and delete an empty location", { tag: "@core" }, async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices/locations");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Locations");
  await expect(row(page, "Home base").locator(".tag")).toHaveText("Default");
  await expect(page.getByRole("button", { name: "Delete Home base" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Delete Home base" })).toHaveCount(0);

  await page.locator(".loc-add").locator("input[name=name]").fill("Workshop");
  await page.getByRole("button", { name: "Add location" }).click();
  await expect(page).toHaveURL(/\/devices\/locations\?ok=location-added$/);
  await expect(page.getByText("Location added.")).toBeVisible();
  await expect(row(page, "Workshop")).toContainText("No devices");

  await page.getByRole("link", { name: "Rename Workshop" }).click();
  const rename = page.locator("dialog[open]");
  await expect(rename.getByRole("heading", { name: "Rename Workshop" })).toBeVisible();
  await expect(rename.locator("input[name=name]")).toHaveValue("Workshop");
  await rename.locator("input[name=name]").fill("Garage");
  await rename.getByRole("button", { name: "Rename" }).click();
  await expect(page.getByText("Location renamed.")).toBeVisible();
  await expect(row(page, "Garage")).toBeVisible();
  await expect(row(page, "Workshop")).toHaveCount(0);

  await page.getByRole("link", { name: "Delete Garage" }).click();
  const del = page.locator("dialog[open]");
  await expect(del.getByRole("heading", { name: "Delete Garage?" })).toBeVisible();
  await expect(del.getByRole("button", { name: "Cancel" })).toBeFocused();
  await del.getByRole("button", { name: "Delete location" }).click();
  await expect(page.getByText("Location deleted.")).toBeVisible();
  await expect(row(page, "Garage")).toHaveCount(0);
  await expectNoOverflow(page, "Locations");
});

// Why: "workshop" next to "Workshop" is the mistake a person makes, so it is the Name field's error in the page's own
// words (in the Add card, and in the rename dialog, which comes back open), the typed value stays, and nothing is created.
test("a name another location has is a field error, in Add and in Rename", async ({ page }) => {
  await page.goto(app.url + "/devices/locations");
  await page.locator(".loc-add").locator("input[name=name]").fill("Hut");
  await page.getByRole("button", { name: "Add location" }).click();
  await expect(page.getByText("Location added.")).toBeVisible();

  await page.locator(".loc-add").locator("input[name=name]").fill("hut");
  await page.getByRole("button", { name: "Add location" }).click();
  await expect(page.locator(".loc-add").locator("input[name=name]")).toHaveValue("hut");
  await expect(page.locator(".loc-add").locator("input[name=name]")).toHaveAttribute("aria-invalid", "true");
  await expect(page.getByText("A location with this name already exists.")).toBeVisible();
  await expect(page.locator(".loc-list .urow")).toHaveCount(2);

  await page.getByRole("link", { name: "Rename Hut" }).click();
  const rename = page.locator("dialog[open]");
  await rename.locator("input[name=name]").fill("HOME BASE");
  await rename.getByRole("button", { name: "Rename" }).click();
  const again = page.locator("dialog[open]");
  await expect(again.getByText("A location with this name already exists.")).toBeVisible();
  await expect(again.locator("input[name=name]")).toHaveValue("HOME BASE");
  await again.getByRole("link", { name: "Cancel" }).click();
  await expect(row(page, "Hut")).toBeVisible();
});

// Why: a device can move into a location after the admin's page was drawn. The delete is then refused by the database
// in the same step, and the page must say so with the count as it is now, link to those devices, draw the list again so
// the row has the blocked Delete, and delete nothing.
test("a delete refused because a device moved in meanwhile says why and blocks the row", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await addLocation(page, "Holiday flat");
  await page.getByRole("link", { name: "Delete Holiday flat" }).hover(); // the page stays as it is drawn: the dialog is not opened yet

  await placeDevice("Holiday flat", 9341, "aa:bb:cc:00:41:01");

  await page.getByRole("link", { name: "Delete Holiday flat" }).click(); // the stale page still offers it
  await page.locator("dialog[open]").getByRole("button", { name: "Delete location" }).click();
  const banner = page.getByRole("alert");
  await expect(banner).toContainText("Couldn’t delete Holiday flat.");
  await expect(banner).toContainText("1 device is in it now.");
  await expect(banner.getByRole("link", { name: "Show its device" })).toHaveAttribute("href", /\/devices\?location=\d+$/);
  await expect(page.getByRole("link", { name: "Delete Holiday flat" })).toHaveCount(0);
  const blocked = page.getByRole("button", { name: "Delete Holiday flat" });
  await expect(blocked).toHaveAttribute("aria-disabled", "true");
  await expect(row(page, "Holiday flat")).toContainText("Move the device to another location to delete this one.");
  await expect(row(page, "Holiday flat")).toContainText("1 device");
});

// Why: only an admin changes the structure of the fleet: an operator has no menu entry and is refused at the address.
test("an operator has no Locations entry and the page refuses them", async ({ page }) => {
  await page.setExtraHTTPHeaders(olivia);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(app.url + "/devices");
  const sub = page.getByRole("navigation", { name: "Devices" });
  await expect(sub.getByRole("link", { name: "List" })).toBeVisible();
  await expect(sub.getByRole("link", { name: "Locations" })).toHaveCount(0);
  const resp = await page.goto(app.url + "/devices/locations");
  expect(resp?.status()).toBe(403);
});

// Why: the page is also used on a phone: the rows, the blocked reason and the Add card must fit 375 px, and the entry is
// in the phone drawer like every other.
test("phone: the list fits and the blocked reason is on the page", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  await addLocation(page, "Boat house");
  await placeDevice("Boat house", 9342, "aa:bb:cc:00:41:02");
  await page.goto(app.url + "/devices/locations");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Locations");
  await expect(page.getByRole("button", { name: "Add location" })).toBeVisible();
  await expect(row(page, "Boat house")).toContainText("Move the device to another location to delete this one.");
  await expectNoOverflow(page, "Locations on a phone");
});

// Why: a browser without script must still be able to rename and delete, and to change its mind: Cancel is a link, not a
// script's button. On a phone the form must be on the screen that opens, with its buttons clear of the fixed status bar,
// or a tap on Delete looks as if nothing happened.
for (const size of [
  { width: 1280, height: 900 },
  { width: 375, height: 812 },
]) {
  test(`without JavaScript Rename and Delete work and can be cancelled at ${size.width} px`, async ({ browser }) => {
    const ctx = await browser.newContext({ javaScriptEnabled: false, extraHTTPHeaders: adam, viewport: size });
    const name = `Cabin ${size.width}`;
    try {
      const page = await ctx.newPage();
      await addLocation(page, name);
      const onScreen = async (button: import("@playwright/test").Locator) => {
        const box = (await button.boundingBox())!;
        const bar = (await page.locator("footer.sb").boundingBox())!;
        expect(box.y).toBeGreaterThanOrEqual(0);
        expect(box.y + box.height).toBeLessThanOrEqual(bar.y);
      };

      await page.getByRole("link", { name: `Rename ${name}` }).click();
      await expect(page).toHaveURL(/\?rename=\d+$/);
      const dlg = page.locator("dialog[open]");
      await onScreen(dlg.getByRole("button", { name: "Rename" }));
      await onScreen(dlg.getByRole("link", { name: "Cancel" }));
      await dlg.getByRole("link", { name: "Cancel" }).click();
      await expect(page).toHaveURL(/\/devices\/locations$/);
      await expect(page.locator("dialog[open]")).toHaveCount(0);

      await page.getByRole("link", { name: `Rename ${name}` }).click();
      await dlg.locator("input[name=name]").fill(`${name} B`);
      await dlg.getByRole("button", { name: "Rename" }).click();
      await expect(page.getByText("Location renamed.")).toBeVisible();
      await expect(row(page, `${name} B`)).toBeVisible();

      await page.getByRole("link", { name: `Delete ${name} B` }).click();
      await expect(page).toHaveURL(/\?delete=\d+$/);
      const card = page.locator(".confirm-card");
      await onScreen(card.getByRole("button", { name: "Delete location" }));
      await card.getByRole("link", { name: "Cancel" }).click();
      await expect(page).toHaveURL(/\/devices\/locations$/);
      await expect(row(page, `${name} B`)).toBeVisible();

      await page.getByRole("link", { name: `Delete ${name} B` }).click();
      await card.getByRole("button", { name: "Delete location" }).click();
      await expect(page.getByText("Location deleted.")).toBeVisible();
      await expect(row(page, `${name} B`)).toHaveCount(0);
    } finally {
      await ctx.close();
    }
  });
}
