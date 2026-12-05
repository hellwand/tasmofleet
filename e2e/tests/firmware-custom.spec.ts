import { test, expect } from "../support/fixtures";
import { pickForUpdate } from "../support/updates";
import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// M2-8: an admin uploads a synthetic image on the Firmware page, an operator
// updates one simulator device with it (ESP8266 1 MB: staged via minimal), and
// wrong images are refused. The synthetic image is the captured ESP8266 header
// plus filler and the simulator's version marker, like simulator.NewImage.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  const out = app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
  expect(out).toContain("created: lamp-1m");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
// The version of an upstream release on purpose: self-built images report the version they were built from.
const version = "16.1.0";

function header(name: string): Buffer {
  return readFileSync(join(__dirname, "..", "..", "testdata", "fixtures", "firmware-headers", name + ".hdr"));
}

/** image is a synthetic uncompressed image; pad > 0 adds incompressible bytes so the 1 MB device needs the staged flow. */
function image(hdr: string, pad: number): Buffer {
  return Buffer.concat([header(hdr), Buffer.alloc(2048, 0x55), Buffer.from(`TASMOFLEET-SIM-VERSION=${version}\0`), randomBytes(pad)]);
}

/** uploads lists the uploaded images among the cached files (an upload's label is its name there). */
const uploads = (page: import("@playwright/test").Page) => page.locator(".fw-crow", { hasText: "e2e build" });

async function upload(page: import("@playwright/test").Page, v: string, name: string, buffer: Buffer, label = "e2e build") {
  await page.goto(app.url + "/firmware");
  await page.getByRole("link", { name: "choose a file" }).click();
  await expect(page.locator("dialog[open]")).toBeVisible();
  await page.getByLabel("Label").fill(label);
  await page.getByLabel("Version").fill(v);
  await page.locator('input[name="image"]').setInputFiles({ name, mimeType: "application/octet-stream", buffer });
  await page.getByRole("button", { name: "Upload" }).click();
}

test("operators see no upload form", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/firmware");
  await expect(page.locator('input[name="image"]')).toHaveCount(0);
  await expect(page.getByRole("link", { name: "choose a file" })).toHaveCount(0);
});

// Why: the drop zone says "Drop a .bin or .bin.gz here"; a dropped file must land in the upload
// form, not be opened by the browser.
test("a file dropped on the drop zone opens the upload form with it", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/firmware");
  const transfer = await page.evaluateHandle(() => {
    const dt = new DataTransfer();
    dt.items.add(new File([new Uint8Array([0xe9, 1, 2, 3])], "dropped.bin", { type: "application/octet-stream" }));
    return dt;
  });
  await page.locator("[data-fw-drop]").dispatchEvent("dragover", { dataTransfer: transfer });
  await page.locator("[data-fw-drop]").dispatchEvent("drop", { dataTransfer: transfer });
  const dlg = page.locator("dialog[open]");
  await expect(dlg.getByRole("heading", { name: "Upload custom firmware" })).toBeVisible();
  expect(await dlg.locator('input[name="image"]').evaluate((i: HTMLInputElement) => i.files?.[0]?.name)).toBe("dropped.bin");
});

test("wrong images are refused with a reason and nothing is stored", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await upload(page, version, "tasmota32-safeboot.bin", image("tasmota32-safeboot.bin", 0));
  await expect(page.locator("#custom-result")).toContainText("never an OTA target");
  await upload(page, version, "tasmota.bin.gz", Buffer.from("this is not firmware ".repeat(200)));
  await expect(page.locator("#custom-result")).toContainText("not a Tasmota/ESP firmware image");
  await page.goto(app.url + "/firmware");
  await expect(uploads(page)).toHaveCount(0);
});

test("upload a custom image, update an ESP8266 with it, delete it", async ({ page, request }) => {
  test.setTimeout(240_000);
  await page.setExtraHTTPHeaders(admin);
  await upload(page, version, "my-build.bin", image("tasmota.bin.gz", 400 * 1024));
  await expect(page.getByRole("heading", { name: "Firmware", exact: true })).toBeVisible();
  const row = uploads(page);
  await expect(row).toContainText(`custom ${version}`);
  await expect(row).toHaveAttribute("title", /ESP8266 \/ .*uploaded as my-build\.bin/);

  await pickForUpdate(page, app.url, ["lamp-1m"]);
  const custom = page.locator(".upd-rel label.rcard", { hasText: "e2e build" });
  await expect(custom).toContainText(`Custom firmware ${version}`);
  await expect(custom.locator("input")).not.toBeChecked(); // never the default
  await custom.click();
  await page.getByRole("button", { name: "Review update" }).click();
  await expect(page.locator(".upd-prow").filter({ hasText: "lamp-1m" })).toContainText("Staged");
  await page.getByRole("button", { name: "Start update", exact: true }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
  await expect(page.locator(".upd-row").filter({ hasText: "lamp-1m" }).getByText("Done", { exact: true })).toBeVisible({ timeout: 200_000 });

  const state = await (await request.get(`http://${env.devices["lamp-1m"].addr}/cm?cmnd=Status%202`)).json();
  expect(state.StatusFWR.Version).toContain(version);

  // upload, use and (below) delete are in the audit log
  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("Upload firmware").first()).toBeVisible();
  await expect(page.locator("table.audittable").getByText("Use uploaded firmware").first()).toBeVisible();

  await page.goto(app.url + "/firmware");
  await uploads(page).locator("summary").click(); // Delete is an entry of the file's row menu
  await uploads(page).getByRole("link", { name: "Delete", exact: true }).click();
  await expect(page.locator("dialog[open]")).toContainText("cannot be downloaded again");
  await page.locator("dialog[open]").getByRole("button", { name: "Delete image" }).click();
  await expect(uploads(page)).toHaveCount(0);
});

// Why (#1093): the file menu is positioned inside the cache card, which cuts off what lies outside it. An uploaded
// image sorts last and is never part of "Delete N unused", so the last row's only Delete entry must not depend on the
// footer below it: its panel has to be whole at the card's end. The footer is hidden to make that case certain; the
// bottom edge of the panel must still hit the panel, not the page behind the card, on a phone and on a wide window.
test("the menu of the last file row is not cut off by the card without the bulk footer", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await upload(page, version, "my-build.bin", image("tasmota.bin.gz", 4 * 1024));
  await expect(uploads(page)).toHaveCount(1);
  for (const width of [375, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(app.url + "/firmware");
    await page.evaluate(() => document.querySelectorAll(".fw-cache-foot").forEach((f) => ((f as HTMLElement).hidden = true)));
    await uploads(page).locator("summary").click();
    const panel = uploads(page).locator(".rowmenu-body");
    await expect(panel.getByRole("link", { name: "Delete", exact: true })).toBeVisible();
    await expect
      .poll(
        () =>
          panel.evaluate((p) => {
            const r = p.getBoundingClientRect();
            const hit = document.elementFromPoint(r.left + r.width / 2, r.bottom - 3);
            return !!hit && p.contains(hit);
          }),
        { message: `panel bottom at ${width}px` },
      )
      .toBe(true);
    await uploads(page).locator("summary").click();
  }
  await uploads(page).locator("summary").click();
  await uploads(page).getByRole("link", { name: "Delete", exact: true }).click();
  await page.locator("dialog[open]").getByRole("button", { name: "Delete image" }).click();
  await expect(uploads(page)).toHaveCount(0);
});

// Why (#897, C3): an image fits one chip family. Planning refuses it for a device of another chip, but the person should
// not have to find that out at the review: the card of an image for another chip than a checked device cannot be
// chosen, and the page says why. The filter of the device list hides devices only, never a firmware card.
test("an image card for another chip than a checked device cannot be chosen", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await upload(page, version, "plug.bin", image("tasmota.bin.gz", 0), "e2e chip 8266");
  await expect(page.locator(".fw-crow", { hasText: "e2e chip 8266" })).toHaveCount(1);
  await upload(page, version, "s3.bin", image("tasmota32.bin", 0), "e2e chip 32");
  await expect(page.locator(".fw-crow", { hasText: "e2e chip 32" })).toHaveCount(1);

  // the row carries the chip only once the device has been read
  await expect(async () => {
    await pickForUpdate(page, app.url, []);
    await expect(page.locator(".upd-pick-row", { hasText: "lamp-1m" })).toContainText("ESP8266", { timeout: 1_000 });
  }).toPass({ timeout: 30_000 });
  const card = (label: string) => page.locator(".upd-rel label.rcard", { hasText: label });
  const hint = page.locator("[data-image-hint]");
  await expect(card("e2e chip 32").locator("input")).toBeEnabled(); // nothing checked: every image can be chosen
  await expect(hint).toBeHidden();

  await card("e2e chip 32").click(); // chosen first, then a device of the other chip is checked
  await page.getByLabel("Select lamp-1m", { exact: true }).check();
  await expect(card("e2e chip 32").locator("input")).toBeDisabled();
  await expect(card("e2e chip 32").locator("input")).not.toBeChecked();
  await expect(card("e2e chip 8266").locator("input")).toBeEnabled();
  await expect(card("e2e chip 8266").locator("input")).not.toBeChecked(); // nothing is checked in its place (C11)
  await expect(hint).toBeVisible();
  await expect(hint).toHaveText("Custom firmware that does not fit the chip of every selected device cannot be chosen. A device whose chip is unknown fits none.");

  await page.locator("[data-select-filter]").fill("no-such-device");
  await expect(card("e2e chip 8266")).toBeVisible();

  await page.locator("[data-select-filter]").fill("");
  await page.getByLabel("Select lamp-1m", { exact: true }).uncheck();
  await expect(card("e2e chip 32").locator("input")).toBeEnabled();
  await expect(hint).toBeHidden();

  for (const label of ["e2e chip 8266", "e2e chip 32"]) {
    await page.goto(app.url + "/firmware");
    const row = page.locator(".fw-crow", { hasText: label });
    await row.locator("summary").click();
    await row.getByRole("link", { name: "Delete", exact: true }).click();
    await page.locator("dialog[open]").getByRole("button", { name: "Delete image" }).click();
    await expect(row).toHaveCount(0);
  }
});
