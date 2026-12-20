import { join } from "node:path";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, startApp } from "../support/stack";

// The Locations page, the last Devices tab (#1341): the list with device counts, Add, Edit (a page, #1342) and Delete
// through a dialog, and the refusals. A location is TasmoFleet's own record, so no device (and no devenv) is needed; the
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
// through the form or dialog a person uses, ends in a redirect with a flash (a refresh never repeats the write), and the
// destructive Delete opens on Cancel like every other destructive dialog.
test("create, edit and delete an empty location", { tag: "@core" }, async ({ page }) => {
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

  await page.getByRole("link", { name: "Edit Workshop" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Edit location");
  await expect(page.locator("input[name=name]")).toHaveValue("Workshop");
  await page.locator("input[name=name]").fill("Garage");
  await page.getByLabel("Broker host").fill("mqtt.garage.example");
  await page.getByLabel("IP ranges").fill("192.168.40.0/24, 10.8.0.0/24");
  await expectNoOverflow(page, "Edit location");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Location saved.")).toBeVisible();
  await expect(row(page, "Garage")).toContainText("Expected: broker, 2 IP ranges");
  await expect(row(page, "Home base")).toContainText("No expected values");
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
// words (in the Add card, and on the Edit page), the typed value stays, and nothing is created.
test("a name another location has is a field error, in Add and in Edit", async ({ page }) => {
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

  await page.getByRole("link", { name: "Edit Hut" }).click();
  await page.locator("input[name=name]").fill("HOME BASE");
  await page.getByLabel("Broker host").fill("mqtt.hut.example");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("A location with this name already exists.")).toBeVisible();
  await expect(page.locator("input[name=name]")).toBeFocused();
  await expect(page.locator("input[name=name]")).toHaveValue("HOME BASE");
  await expect(page.getByLabel("Broker host")).toHaveValue("mqtt.hut.example"); // nothing typed is lost
  await page.getByRole("link", { name: "Cancel" }).click();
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

// Why (#1342): after a move to another place a device still talks to the old broker. Its page must say so beside the value,
// keep what is right out of the way in a fold, and fit a phone, where the expected value stands under the device's own.
test("the device page shows what differs from the location", async ({ page }) => {
  await addLocation(page, "Barn");
  await placeDevice("Barn", 9343, "aa:bb:cc:00:41:03");
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(join(app.dataDir, "tasmofleet.db"));
  db.exec("PRAGMA busy_timeout=5000");
  db.prepare("UPDATE devices SET mqtt_host = 'mqtt.old.example' WHERE id = 9343").run();
  db.close();
  await page.goto(app.url + "/devices/locations");
  await page.getByRole("link", { name: "Edit Barn" }).click();
  await page.getByLabel("Broker host").fill("mqtt.barn.example");
  await page.getByLabel("IP ranges").fill("127.0.0.0/8");
  await page.getByLabel("Time zone").fill("99");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByText("Location saved.")).toBeVisible();

  const card = page.locator("#devloc");
  for (const size of [
    { width: 1280, height: 900 },
    { width: 375, height: 812 },
  ]) {
    await page.setViewportSize(size);
    await page.goto(app.url + "/devices/9343");
    await expect(card.getByRole("heading", { name: "Location: Barn" })).toBeVisible();
    await expect(card).toContainText("1 differs");
    await expect(card.getByText("mqtt.old.example:1883")).toBeVisible();
    await expect(card.getByText("mqtt.barn.example")).toBeVisible();
    await expect(card).toContainText("Not known yet: time zone.");
    await expect(card.getByText("IP address")).toBeHidden();
    await card.getByText("1 as expected").click();
    await expect(card.getByText("IP address")).toBeVisible();
    await expectNoOverflow(page, `Device page at ${size.width} px`);
  }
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

// Why: a browser without script must still be able to edit and delete, and to change its mind: Cancel is a link, not a
// script's button. On a phone the confirmation must be on the screen that opens, with its buttons clear of the fixed status bar,
// or a tap on Delete looks as if nothing happened.
for (const size of [
  { width: 1280, height: 900 },
  { width: 375, height: 812 },
]) {
  test(`without JavaScript Edit and Delete work and can be cancelled at ${size.width} px`, async ({ browser }) => {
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

      await page.getByRole("link", { name: `Edit ${name}` }).click();
      await expect(page).toHaveURL(/\?edit=\d+$/);
      await page.getByRole("link", { name: "Cancel" }).click();
      await expect(page).toHaveURL(/\/devices\/locations$/);

      await page.getByRole("link", { name: `Edit ${name}` }).click();
      await page.locator("input[name=name]").fill(`${name} B`);
      await page.getByRole("button", { name: "Save changes" }).click();
      await expect(page.getByText("Location saved.")).toBeVisible();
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
