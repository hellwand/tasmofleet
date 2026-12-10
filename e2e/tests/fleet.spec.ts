import { mkdirSync } from "node:fs";
import { deviceBox } from "../support/devicelist";
import { openAdvanced, pickForUpdate, quickPick, startUpdate, txnState } from "../support/updates";
import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Mixed fleet from tasmofleet-devenv: MQTT and HTTP-only devices, ESP8266 1 MB
// (staged), ESP32 (direct), an unknown chip (must be refused). The firmware
// source is the devenv upstream, selected with FIRMWARE_UPSTREAM_OVERRIDE.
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

test("mixed fleet view shows MQTT and HTTP-only devices online", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/devices");
  for (const name of ["lamp-1m", "esp32-dimmer", "plug-4m-http", "esp32s3-http", "mystery-chip"]) {
    await expect(page.getByRole("link", { name, exact: true })).toBeVisible();
  }
  for (const name of ["lamp-1m", "plug-4m-http"]) {
    const row = page.getByRole("row").filter({ hasText: name });
    await expect(row.getByText("Online", { exact: true })).toBeVisible({ timeout: 30_000 });
  }
});

// The picker on /updates/new: it starts with every outdated device that can be updated, the quick
// selection must leave out devices that cannot be updated, the plan beside it counts along, and the
// preview must then list exactly the chosen devices. Without JavaScript the same menu selects on the
// server.
async function waitAllReachable(page: import("@playwright/test").Page) {
  await page.goto(app.url + "/devices");
  for (const name of ["lamp-1m", "esp32-dimmer", "plug-4m-http", "esp32s3-http", "mystery-chip"]) {
    await expect(page.getByRole("row").filter({ hasText: name }).getByText("Online", { exact: true })).toBeVisible({ timeout: 30_000 });
  }
}


test("update picker: outdated preselected, quick selection, the plan counts along, preview lists the selection", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await waitAllReachable(page);
  await page.goto(app.url + "/updates/new");
  const boxes = page.locator("input[name=id]:not(:disabled)");
  const checked = page.locator("input[name=id]:checked");
  const plan = page.locator("[data-plan-devices]");
  const total = await boxes.count();
  expect(total).toBeGreaterThan(2);
  const outdated = await page.locator('[data-update="1"] input[name=id]:not(:disabled)').count();
  await expect(checked).toHaveCount(outdated);
  await expect(plan).toHaveText(String(outdated));

  await quickPick(page, "Devices that can be updated");
  await expect(checked).toHaveCount(total);
  await expect(plan).toHaveText(String(total));
  await expect(page.locator("[data-select-n]")).toHaveText(`${total} selected`);
  await boxes.first().uncheck();
  await expect(plan).toHaveText(String(total - 1));
  await quickPick(page, /^All ESP32-S3/);
  await expect(checked).toHaveCount(1);
  await quickPick(page, "None");
  await expect(checked).toHaveCount(0);
  await expect(plan).toHaveText("0");

  await quickPick(page, "Devices that can be updated");
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await page.getByRole("button", { name: "Review update" }).click();
  await expect(page.getByRole("heading", { name: /^5 · Review/ })).toBeVisible();
  await expect(page.locator(".upd-prow")).toHaveCount(total);
});

test("update picker without JavaScript: the quick selection works on the server", async ({ browser }) => {
  const ctx = await browser.newContext({ javaScriptEnabled: false, extraHTTPHeaders: admin });
  const page = await ctx.newPage();
  await page.goto(app.url + "/updates/new");
  const eligible = await page.locator("input[name=id]:not(:disabled)").count();
  await quickPick(page, "Devices that can be updated");
  await expect(page.locator("input[name=id]:checked")).toHaveCount(eligible);
  await quickPick(page, "None");
  await expect(page.locator("input[name=id]:checked")).toHaveCount(0);
  await ctx.close();
});

test("a device that is excluded from OTA is not selectable and says why", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "esp32-dimmer", exact: true }).click();
  await page.getByRole("link", { name: "Edit" }).click();
  await page.getByLabel("Skip in firmware updates").check();
  await page.getByRole("button", { name: "Save changes" }).click();
  await page.goto(app.url + "/updates/new");
  const row = page.locator("label.upd-pick-row").filter({ hasText: "esp32-dimmer" });
  await expect(row.locator("input[name=id]")).toBeDisabled();
  await expect(row).toContainText("Excluded from updates");
  await quickPick(page, "Devices that can be updated");
  await expect(row.locator("input[name=id]")).not.toBeChecked();
  // undo, later tests use the device
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "esp32-dimmer", exact: true }).click();
  await page.getByRole("link", { name: "Edit" }).click();
  await page.getByLabel("Skip in firmware updates").uncheck();
  await page.getByRole("button", { name: "Save changes" }).click();
});

test("device list: the bulk bar offers switching, asks first for several devices", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await waitAllReachable(page);
  const bar = page.getByRole("region", { name: "Selected devices" });
  await expect(bar).toBeHidden();
  await deviceBox(page, "lamp-1m").check();
  await expect(bar).toBeVisible();
  await expect(bar).toContainText("1 device selected");
  await deviceBox(page, "plug-4m-http").check();
  await expect(bar).toContainText("2 devices selected");
  await bar.getByRole("button", { name: "Power off", exact: true }).click();
  // #1145: the bar asks in a dialog on the list itself (nothing sent yet), not on a scope page of its own
  const dialog = page.getByRole("dialog", { name: "Power off" });
  await expect(dialog.getByRole("button", { name: "Power off 2 devices" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Bulk action", level: 1 })).toHaveCount(0);
  await dialog.getByRole("button", { name: "Power off 2 devices" }).click();
  await expect(page.getByRole("heading", { name: "Power off finished", level: 1 })).toBeVisible();
  // an operator cannot open the audit log, so the result does not offer it (#1145)
  await expect(page.getByRole("link", { name: "Audit log" })).toHaveCount(0);
  // #1131: a row says what the relays are now, and carries no Succeeded badge (the tile counts it)
  await expect(page.locator(".bk-rrow").filter({ hasText: "lamp-1m" })).toContainText("Power is off");
  await expect(page.locator(".bk-rrow").filter({ hasText: "plug-4m-http" })).toContainText("Power is off");
  await page.goto(app.url + "/devices");
  await deviceBox(page, "lamp-1m").check();
  await bar.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(bar).toBeHidden();
});

// Switching a relay must not move the table: columns have fixed widths and
// only the power cell is swapped.
test("toggling a relay does not move the device table", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await waitAllReachable(page);
  const box = () => page.locator("table.devtable").evaluate((t) => {
    const r = t.getBoundingClientRect();
    const cells = [...t.querySelectorAll("tbody tr:first-child td")].map((c) => Math.round(c.getBoundingClientRect().width));
    return { x: r.x, y: r.y, w: r.width, h: r.height, cells };
  });
  const row = page.getByRole("row").filter({ hasText: "esp32s3-http" });
  const button = row.getByRole("switch", { name: /relay 1$/ });
  const before = await box();
  const pressed = (await button.getAttribute("aria-checked"))!;
  await button.click();
  await expect(row.getByRole("switch", { name: /relay 1$/ })).not.toHaveAttribute("aria-checked", pressed);
  const after = await box();
  expect(Math.abs(after.x - before.x)).toBeLessThanOrEqual(1);
  expect(Math.abs(after.y - before.y)).toBeLessThanOrEqual(1);
  expect(Math.abs(after.w - before.w)).toBeLessThanOrEqual(1);
  expect(Math.abs(after.h - before.h)).toBeLessThanOrEqual(1);
  expect(after.cells).toEqual(before.cells);
});

// Retry: cancel a just-started update, then retry it. The retry is a new
// transaction linked both ways, planned afresh; the original stays as it was.
test("a cancelled transaction can be retried; both transactions link to each other", async ({ page }) => {
  test.setTimeout(240_000);
  await page.setExtraHTTPHeaders(operator);
  await waitAllReachable(page);
  await pickForUpdate(page, app.url, ["esp32c3-sensor"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await startUpdate(page);
  const original = page.url();
  await page.getByRole("link", { name: "Cancel remaining" }).click();
  await page.locator("dialog[open]").getByRole("button", { name: "Cancel remaining" }).click();
  await expect(page.locator("#batch-summary")).toContainText("1 cancelled", { timeout: 60_000 });
  await expect(page.getByRole("link", { name: "Retry failed" })).toBeVisible({ timeout: 30_000 });
  await page.getByRole("link", { name: "Retry failed" }).click();
  await expect(page.getByRole("button", { name: /Start retry of 1 device/ })).toBeVisible(); // confirmation first, nothing created yet
  await page.getByRole("button", { name: /Start retry of 1 device/ }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
  const retry = page.url();
  expect(retry).not.toBe(original);
  await expect(page.getByText(/Retry of/)).toBeVisible();
  await page.goto(original);
  await expect(page.getByText(/Retried in/)).toBeVisible();
  await expect(page.getByRole("link", { name: /TX-\d+/ }).first()).toBeVisible();
  await page.goto(retry);
  await expect(txnState(page)).toHaveText("Succeeded", { timeout: 200_000 });
});

test("address links open the device page without credentials", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/devices");
  const row = page.getByRole("row").filter({ hasText: "lamp-1m" });
  const link = row.locator("a.ext");
  const [host, port] = env.devices["lamp-1m"].addr.split(":");
  await expect(link).toHaveAttribute("href", `http://${host}:${port}`);
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", "noopener noreferrer");
  expect(await link.getAttribute("href")).not.toContain("@");
});

// ESP32-S2 has two upstream builds behind one image tag (#88): the preview refuses it without a
// choice, offers both builds, and after the choice shows the file and starts the job.
test("ESP32-S2: refused until a build is chosen, then previewed and started", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(240_000);
  await page.setExtraHTTPHeaders(operator);
  await pickForUpdate(page, app.url, ["esp32s2-board"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await page.getByRole("button", { name: "Review update" }).click();

  const row = page.locator(".upd-prow").filter({ hasText: "esp32s2-board" });
  await expect(row).toContainText("Choose the build");
  await expect(row.getByRole("radio")).toHaveCount(2);
  await expect(row.getByRole("radio", { checked: true }), "nothing is preselected").toHaveCount(0);
  await expect(row).toContainText("native USB");
  await expect(page.getByRole("button", { name: "Start update", exact: true }), "no choice, nothing to start").toHaveCount(0);
  // UX_SHOTS=<dir> keeps screenshots of the picker (375 and 1280, light and dark).
  const shots = process.env.UX_SHOTS;
  if (shots) {
    mkdirSync(shots, { recursive: true });
    for (const width of [375, 1280]) {
      await page.setViewportSize({ width, height: 900 });
      for (const scheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme: scheme });
        await page.screenshot({ path: `${shots}/picker-${width}-${scheme}.png`, fullPage: true });
      }
    }
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.emulateMedia({ colorScheme: "light" });
  }

  await row.locator("label.rcard", { hasText: "s2cdc" }).click();
  await page.getByRole("button", { name: "Recheck" }).click();
  const after = page.locator(".upd-prow").filter({ hasText: "esp32s2-board" });
  await expect(after).toContainText("tasmota32s2cdc.bin");
  await expect(after).toContainText("Build s2cdc");
  await page.getByRole("button", { name: "Start update", exact: true }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
  await expect(page.locator(".upd-row").filter({ hasText: "esp32s2-board" })).toBeVisible();
  await expect(page.locator("body")).toContainText("build s2cdc");

  // #186: the next update of the same board preselects the build chosen above, says so, keeps the
  // choice visible and changeable, and "Forget" puts it back to "choose".
  // The board is busy until the job ends; its box is disabled meanwhile.
  await expect(async () => {
    await page.goto(app.url + "/updates/new");
    await expect(page.getByLabel("Select esp32s2-board", { exact: true })).toBeEnabled({ timeout: 2_000 });
  }).toPass({ timeout: 150_000 });
  await pickForUpdate(page, app.url, ["esp32s2-board"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await openAdvanced(page);
  await page.locator("select[name=policy]").selectOption("reinstall"); // the board already runs 16.1.0
  await page.getByRole("button", { name: "Review update" }).click();
  const again = page.locator(".upd-prow").filter({ hasText: "esp32s2-board" });
  await expect(again).toContainText("remembered from your last update");
  await expect(again).toContainText("Build s2cdc");
  await expect(again.getByRole("radio"), "a remembered row has no radios: Start takes what the screen says").toHaveCount(0);
  if (shots) {
    for (const width of [375, 1280]) {
      await page.setViewportSize({ width, height: 900 });
      for (const scheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme: scheme });
        await page.screenshot({ path: `${shots}/remembered-${width}-${scheme}.png`, fullPage: true });
      }
    }
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.emulateMedia({ colorScheme: "light" });
  }
  await again.getByRole("button", { name: "Forget" }).click({ timeout: 10_000 });
  const forgotten = page.locator(".upd-prow").filter({ hasText: "esp32s2-board" });
  await expect(forgotten).toContainText("Choose the build");
  await expect(forgotten.getByRole("radio", { checked: true }), "forgotten: nothing preselected").toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("remembered from your last update");
});

test("update batch: preview, staged ESP8266 and direct ESP32 succeed, unknown chip is refused", { tag: "@core" }, async ({ page, request }) => {
  test.setTimeout(240_000);
  const addr = env.devices["lamp-1m"].addr;
  const otaBefore = (await (await request.get(`http://${addr}/cm?cmnd=OtaUrl`)).json()).OtaUrl;
  await page.setExtraHTTPHeaders(operator);
  await pickForUpdate(page, app.url, ["lamp-1m", "esp32-dimmer", "mystery-chip"]);
  const lampId = await page.getByLabel("Select lamp-1m", { exact: true }).getAttribute("value");
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await page.getByRole("button", { name: "Review update" }).click();

  const preview = (name: string) => page.locator(".upd-prow").filter({ hasText: name });
  await expect(preview("lamp-1m")).toContainText("Staged: minimal firmware first");
  await expect(preview("esp32-dimmer")).toContainText("→ 16.1.0");
  await expect(preview("esp32-dimmer")).not.toContainText("Staged");
  await expect(preview("mystery-chip")).toContainText(/refuse/i);

  await page.getByRole("button", { name: "Start update", exact: true }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
  // Calm live view: while the update runs, no device row changes its size or position, so
  // nothing below it jumps (one line per row, the state in a box of fixed width).
  // One evaluation finds the rows and measures them. locator.evaluateAll finds them first and measures them in a
  // second step, and the page refreshes the rows on every job event (htmx swaps the innerHTML of #txn-rows-a and -b): a swap
  // between the two steps leaves the handles on rows that are no longer in the page, and a detached element measures
  // 0/0. That is no layout of the page (it holds two rows with a box all the time) and no user can see it; it was
  // the flake of #218 (CI run 40938108311: baseline 0/0 and 0/0, then 285/48 and 333/48; CI run 46378618013: baseline
  // 285/48 and 333/48, then 0/0 and 0/0; both green on a rerun). Forced by
  // answering every refresh with a changed data-v every ~30 ms: through locator.evaluateAll about 5 % of the samples
  // measured 0/0 with isConnected false, in one evaluation none of them did.
  const layout = () => page.evaluate(() => [...document.querySelectorAll(".upd-row")].map((e) => `${Math.round(e.getBoundingClientRect().top)}/${Math.round(e.getBoundingClientRect().height)}`));
  // The device behind the job is silent while it flashes: its page says "Updating", not a red failure.
  // The hold lasts as long as the job, about 15 s for the staged flow at the devenv's time scale (#20):
  // the device page is opened directly, not through the device list, whose click took 46 s on a
  // loaded CI runner, after the job had already succeeded.
  const second = await page.context().newPage();
  await second.setExtraHTTPHeaders(operator);
  await second.goto(`${app.url}/devices/${lampId}`);
  await expect(second.locator("#devhd .dv-st")).toHaveText("Updating");
  const consoleTab = second.locator("nav.utabs [aria-disabled=true]", { hasText: "Console" });
  await expect(consoleTab, "the tab stays, disabled, with the reason as its title").toHaveAttribute("title", /Unavailable while/);
  await expect(second.getByRole("button", { name: "Back up", exact: true }), "nothing that needs the device is offered while it is held").toBeDisabled();
  await expect(second.getByRole("heading", { name: "Activity" })).toBeVisible();
  // The Console page of that device: its tab cannot be used, but it is the page you are on, so it is not drawn grey.
  await second.goto(second.url() + "/console");
  await expect(second.locator("nav.utabs a[aria-current=page]")).toHaveText("Console");
  await expect(second.locator("nav.utabs a[aria-current=page]")).toHaveCSS("opacity", "1");
  await expect(second.locator("h1"), "the header is the same on every tab").toHaveText("lamp-1m");
  await second.close();
  // The baseline is taken from rows that have a box. A row that is not laid out yet measures 0/0 (CI run
  // 40938108311: baseline 0/0 and 0/0, then 285/48 and 333/48 from the first sample on), which is not a
  // layout move of the page. toBeVisible alone was not enough (the same failure came back in the v0.21.0
  // tag run, #218): the measurement itself is polled until both rows report a box, and that
  // measurement is the baseline. Every sample below is the same atomic measurement (see layout above).
  for (const name of ["lamp-1m", "esp32-dimmer"]) await expect(page.locator(".upd-row").filter({ hasText: name })).toBeVisible();
  await expect.poll(async () => (await layout()).filter((box) => !box.endsWith("/0")).length, { message: "both device rows get a box before the baseline", timeout: 15_000 }).toBe(2);
  const before0 = await layout();
  for (let i = 0; i < 6; i++) {
    await page.waitForTimeout(1000);
    expect(await layout(), "device rows must not move while the update runs").toEqual(before0);
  }
  for (const name of ["lamp-1m", "esp32-dimmer"]) {
    await expect(page.locator(".upd-row").filter({ hasText: name }).getByText("Done", { exact: true })).toBeVisible({ timeout: 200_000 });
  }

  // The log of a device is persisted with the job: timestamped lines, still there after a reload.
  await page.reload();
  await expect(txnState(page)).toHaveText("Succeeded");
  await expect(page.locator("#log-lines .upd-log-at").first()).toHaveText(/^\d\d:\d\d:\d\d$/);

  // the staged flow changes OtaUrl twice; it must be back where it was
  const ota = await (await request.get(`http://${addr}/cm?cmnd=OtaUrl`)).json();
  expect(ota.OtaUrl).toBe(otaBefore);
});

// Push where possible (F-9): an ESP32 gets the image by upload, an ESP8266 in the same
// transaction downloads it as usual; the preview says which and why, nothing is refused.
// The ESP32's OtaUrl is never touched.
test("push where possible: ESP32 is updated by upload, ESP8266 downloads, nothing refused", { tag: "@core" }, async ({ page, request }) => {
  test.setTimeout(240_000);
  const addr = env.devices["esp32-dual-ota"].addr;
  const otaBefore = (await (await request.get(`http://${addr}/cm?cmnd=OtaUrl`)).json()).OtaUrl;
  await page.setExtraHTTPHeaders(operator);
  await pickForUpdate(page, app.url, ["esp32-dual-ota", "plug-4m"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await openAdvanced(page);
  await page.locator("select[name=delivery]").selectOption("push");
  await page.getByRole("button", { name: "Review update" }).click();

  await page.locator("details.upd-details > summary").click(); // the delivery sentence is in What happens' Details
  await expect(page.getByText(/uploads the file to 1 device; the others fetch/)).toBeVisible();
  const preview = (name: string) => page.locator(".upd-prow").filter({ hasText: name });
  await expect(preview("esp32-dual-ota")).toContainText("→ 16.1.0");
  await expect(preview("esp32-dual-ota")).toContainText("Push upload.");
  await expect(preview("plug-4m")).toContainText("→ 16.1.0");
  await expect(preview("plug-4m")).toContainText(/Downloads instead: .*ESP8266/);

  await page.getByRole("button", { name: "Start update", exact: true }).click();
  await expect(page).toHaveURL(/\/transactions\/\d+$/);
  await expect(page.locator(".upd-row").filter({ hasText: "esp32-dual-ota" })).toContainText("· upload");
  await expect(page.locator(".upd-row").filter({ hasText: "plug-4m" })).not.toContainText("· upload");
  for (const name of ["esp32-dual-ota", "plug-4m"]) {
    await expect(page.locator(".upd-row").filter({ hasText: name }).getByText("Done", { exact: true })).toBeVisible({ timeout: 200_000 });
  }
  const ota = await (await request.get(`http://${addr}/cm?cmnd=OtaUrl`)).json();
  expect(ota.OtaUrl, "a push update must not touch OtaUrl").toBe(otaBefore);
  const status = await (await request.get(`http://${addr}/cm?cmnd=Status%202`)).json();
  expect(status.StatusFWR.Version).toContain("16.1.0");
});

// Push into safeboot (#30): an ESP32 with the safeboot layout (the image does not fit its running
// partition, /up asks for the detour) is previewed as a push through safeboot, not as a download.
test("push where possible: a safeboot-layout ESP32 is previewed as a push through safeboot", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await pickForUpdate(page, app.url, ["esp32-safeboot-layout"]);
  await page.locator(".upd-rel label.rcard", { hasText: "Tasmota 16.1.0" }).click();
  await openAdvanced(page);
  await page.locator("select[name=delivery]").selectOption("push");
  await page.getByRole("button", { name: "Review update" }).click();
  const row = page.locator(".upd-prow").filter({ hasText: "esp32-safeboot-layout" });
  await expect(row).toContainText("→ 16.1.0");
  await expect(row).toContainText("Push upload through safeboot");
  await expect(row).not.toContainText("Downloads instead");
  await expect(page.getByRole("button", { name: "Start update", exact: true })).toBeEnabled();
});

test("backup now, download is admin only", async ({ page, request }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "plug-4m", exact: true }).click();
  await page.getByRole("button", { name: "Back up", exact: true }).click(); // the device header's button
  await expect(page.getByText(/Backup taken/).first()).toBeVisible({ timeout: 30_000 });
  const id = (await page.url().match(/devices\/(\d+)/))![1];
  await page.goto(`${app.url}/devices/${id}/backups`);
  // design v2 (P10): the backup row shows Download and Restore… inline (.bk-acts); Keep forever and Delete… sit in its row menu (#1124)
  await expect(page.locator(".bk-acts")).not.toHaveCount(0);
  await expect(page.locator(".bk-acts a", { hasText: "Download" })).toHaveCount(0);

  await page.setExtraHTTPHeaders(admin);
  await page.goto(`${app.url}/devices/${id}/backups`);
  const href = await page.locator(".bk-acts a", { hasText: "Download" }).first().getAttribute("href");
  const asOperator = await request.get(app.url + href!.replace(/^\/tasmofleet/, ""), { headers: operator, maxRedirects: 0 });
  expect(asOperator.status()).toBe(403);
  const asAdmin = await request.get(app.url + href!, { headers: admin });
  expect(asAdmin.status()).toBe(200);
  // the file name says which device it is from (#55), not "<stamp>-dmp.dmp"
  expect(asAdmin.headers()["content-disposition"]).toMatch(/^attachment; filename="plug-4m-\d{8}T\d{6}Z(-snapshot|-decoded)?\.(dmp|json)"; filename\*=UTF-8''plug-4m-\d{8}T\d{6}Z(-snapshot|-decoded)?\.(dmp|json)$/);
});

// Why (#1145): Restart was a scope page plus a second click ("tick, Restart, Restart 3 devices, Back" = 4 pages for
// one action). The bar asks the server for a dialog on the list and its own button runs the restart: the result is the
// next page. The server holds the token of that dialog, so the run restarts what the dialog showed. This test runs last
// in the file: the restarted simulators are offline for a moment.
test("bulk Restart: three ticked devices open a dialog, and the result follows without a scope page", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await waitAllReachable(page);
  const bar = page.getByRole("region", { name: "Selected devices" });
  for (const name of ["lamp-1m", "plug-4m-http", "esp32s3-http"]) await deviceBox(page, name).check();
  await expect(bar).toContainText("3 devices selected");
  const restart = bar.getByRole("button", { name: "Restart", exact: true });
  await restart.click();
  const dialog = page.getByRole("dialog", { name: "Restart devices" });
  await expect(dialog).toBeVisible();
  await expect(page).toHaveURL(/\/devices$/);
  await expect(page.getByRole("heading", { name: "Bulk action", level: 1 })).toHaveCount(0);
  await expect(dialog).toContainText("Relays switch off for a few seconds");
  await expect(dialog.getByLabel("Restart a few at a time")).toHaveValue("3");
  await expect(dialog.locator("[data-bulk-skip]")).toHaveCount(0); // everyone answers: nothing to say about skipped devices
  // Cancel closes it and gives the focus back to the button that asked
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
  await expect(restart).toBeFocused();
  // asking again draws a fresh dialog (a new token); its verb runs the restart and the result is the next page
  await restart.click();
  await page.getByRole("dialog", { name: "Restart devices" }).getByRole("button", { name: "Restart 3 devices" }).click();
  await expect(page).toHaveURL(/\/devices\/bulk\/result\/\d+/);
  await expect(page.getByRole("heading", { name: /^Restart (running|finished)$/, level: 1 })).toBeVisible();
});
