import type { Page } from "@playwright/test";
import { deviceBox, deviceEntry } from "../support/devicelist";
import { test, expect } from "../support/fixtures";
import { expectNoOverflow } from "../support/layout";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Why (#1621): the bulk Edit changes what TasmoFleet stores (tags, environment) and sends nothing, so it must work
// for a selection that no device answers for, where every device action of the bar is off. The person sees each
// device before -> after, saves, and finds the tag where the list filters by it.
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
let app: App;
let env: Devenv;
let online = "";
const dead = "garage-plug-offline";

test.describe.configure({ mode: "serial" });
test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  online = Object.keys(env.devices)[0];
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir({ ...env.devices, [dead]: { ...Object.values(env.devices)[0], addr: "127.0.0.1:1", topic: "garage_plug_offline" } })]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});
test.use({ extraHTTPHeaders: adam });

async function open(page: Page, width: number) {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(app.url + "/devices");
  await expect(deviceEntry(page, online).getByText("Online", { exact: true }).first()).toBeVisible({ timeout: 40_000 });
  await expect(deviceEntry(page, dead).getByText("Unknown", { exact: true }).first()).toBeVisible({ timeout: 60_000 });
}

for (const width of [1280, 375]) {
  test(`at ${width}px an all-offline selection is edited: Edit… is on while Restart is off, preview, save, the list filters by the tag`, async ({ page }) => {
    test.setTimeout(120_000);
    const tag = `bulk-${width}`;
    await open(page, width);
    const bar = page.locator("[data-bulkbar]");
    if (width === 375) await page.locator("label.dcard-sel", { has: deviceBox(page, dead) }).click();
    else await deviceBox(page, dead).check();
    await expect(bar).toBeVisible();
    // the device actions are off (nothing answers), Edit… is on: it needs a selection and no live device
    await expect(bar.getByRole("button", { name: "Power on", exact: true })).toBeDisabled();
    const edit = bar.getByRole("button", { name: "Edit…" });
    await expect(edit).toBeEnabled();
    await edit.click();

    const dialog = page.locator("dialog#dlg-bulk");
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("heading", { name: "Edit 1 device" })).toBeVisible();
    await expect(dialog).toContainText("so the 1 that is not online is included");
    await dialog.getByLabel("Add tags").fill(`${tag}, outdoor`);
    await dialog.getByLabel("Environment").selectOption("lab");
    await expectNoOverflow(page, "bulk edit form");
    await dialog.getByRole("button", { name: "Preview" }).click();

    await expect(dialog.getByRole("heading", { name: "Edit 1 device: preview" })).toBeVisible();
    const row = dialog.locator("tbody tr", { hasText: dead });
    await expect(row).toContainText(tag); // the earlier width saved its own tag on the same device
    await expect(row).toContainText("Lab");
    await expectNoOverflow(page, "bulk edit preview");
    // Back keeps what was typed
    await dialog.getByRole("button", { name: "Back" }).click();
    await expect(dialog.getByLabel("Add tags")).toHaveValue(`${tag}, outdoor`);
    await dialog.getByRole("button", { name: "Preview" }).click();
    await dialog.getByRole("button", { name: "Save 1 device" }).click();

    await expect(dialog.getByRole("heading", { name: "Saved 1 device" })).toBeVisible();
    await expect(dialog).toContainText("Nothing was sent to the devices.");
    await dialog.getByRole("button", { name: "Close" }).click();
    await expect(dialog).toBeHidden();

    await page.goto(app.url + `/devices?tag=${tag}`);
    await expect(deviceEntry(page, dead).first()).toBeVisible();
    await expect(deviceEntry(page, online)).toHaveCount(0);
  });
}

// Why: a save the server refuses or fails must never end in silence. The dialog draws only a successful answer, so any
// other makes the pressed button post natively and the person gets the server's page with the reason.
for (const status of [403, 500]) {
  test(`a save answered with ${status} shows the error page`, async ({ page }) => {
    test.setTimeout(120_000);
    await open(page, 1280);
    await deviceBox(page, dead).check();
    await page.locator("[data-bulkbar]").getByRole("button", { name: "Edit…" }).click();
    const dialog = page.locator("dialog#dlg-bulk");
    await dialog.getByLabel("Add tags").fill("refused");
    await dialog.getByRole("button", { name: "Preview" }).click();
    const save = dialog.getByRole("button", { name: "Save 1 device" });
    await expect(save).toBeVisible();
    await page.route("**/devices/bulk/edit", (route) => route.fulfill({ status, contentType: "text/html", body: `<h1>Refused with ${status}</h1>` }));
    await save.click();
    await expect(page.getByRole("heading", { name: `Refused with ${status}` })).toBeVisible();
  });
}

// openPreview selects the offline device, adds the tag and stops at the preview; it returns the dialog.
async function openPreview(page: Page, tag: string) {
  await open(page, 1280);
  await deviceBox(page, dead).check();
  await page.locator("[data-bulkbar]").getByRole("button", { name: "Edit…" }).click();
  const dialog = page.locator("dialog#dlg-bulk");
  await dialog.getByLabel("Add tags").fill(tag);
  await dialog.getByRole("button", { name: "Preview" }).click();
  await expect(dialog.getByRole("button", { name: "Save 1 device" })).toBeVisible();
  return dialog;
}

// Why: a proxy can fail one request and pass the next. The post the button then repeats natively must still say that it
// is a save; without its step the server drew the empty first step, with no word about what happened.
test("a save that fails once is repeated as a save, not as the first step", async ({ page }) => {
  test.setTimeout(120_000);
  const dialog = await openPreview(page, "once");
  const bodies: string[] = [];
  await page.route("**/devices/bulk/edit", async (route) => {
    bodies.push(route.request().postData() ?? "");
    if (bodies.length === 1) await route.fulfill({ status: 502, contentType: "text/html", body: "<h1>Bad gateway</h1>" });
    else await route.continue();
  });
  await dialog.getByRole("button", { name: "Save 1 device" }).click();
  await expect(page.getByRole("heading", { name: "Saved 1 device" })).toBeVisible();
  expect(bodies).toHaveLength(2);
  expect(bodies[1]).toContain("step=save");
});

// Why: Back during a save replaced the dialog, and the person never saw what the save did.
test("Back is off while a save is being answered", async ({ page }) => {
  test.setTimeout(120_000);
  const dialog = await openPreview(page, "slow");
  let answer = () => {};
  const held = new Promise<void>((resolve) => (answer = resolve));
  await page.route("**/devices/bulk/edit", async (route) => {
    await held;
    await route.continue();
  });
  await expect(dialog.getByRole("button", { name: "Back" })).toBeEnabled();
  await dialog.getByRole("button", { name: "Save 1 device" }).click();
  await expect(dialog.getByRole("button", { name: "Back" })).toBeDisabled();
  answer();
  await expect(dialog.getByRole("heading", { name: "Saved 1 device" })).toBeVisible();
});
