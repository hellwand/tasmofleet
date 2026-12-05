import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv } from "../support/stack";
import { checkTablePage, tablePageCases } from "../support/table-pages";

// #895, #896: an admin adds a build profile from existing Tasmota build files, builds it on the builder and finds the
// image on the update page. The builder is devenv's fake one (the real builder API with a fake git and PlatformIO),
// so the spec needs no toolchain and no internet.
// builderd runs only on Linux (it cannot hide its token from build processes elsewhere), so devenv starts no builder
// on other systems and this spec has nothing to build on there (#896).
test.skip(process.platform !== "linux", "the firmware builder runs only on Linux: devenv starts no builder here (#896)");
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
      TASMOFLEET_BUILDER_URL: env.vars.DEVENV_BUILDER_URL,
      TASMOFLEET_BUILDER_TOKEN: env.vars.DEVENV_BUILDER_TOKEN,
    },
  });
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

const builderLink = (page: import("@playwright/test").Page) => page.getByRole("navigation", { name: "Updates" }).getByRole("link", { name: "Builder" });

// Why: build files can hold Wi-Fi and MQTT passwords, so the builder is an admin's page: an operator has no menu
// entry and the address answers 403.
test("operators have no builder entry and are refused", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/firmware");
  await expect(builderLink(page)).toHaveCount(0);
  const r = await page.goto(app.url + "/firmware/builder");
  expect(r?.status()).toBe(403);
});

test("add a profile, build it, find the image on the update page", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/firmware");
  await builderLink(page).click();
  await expect(page.getByRole("heading", { name: "Firmware builder", level: 1 })).toBeVisible();
  await expect(page.getByText("No profiles yet.")).toBeVisible();

  const secret = "WIFI-PASSWORD-e2e-MARKER";
  const form = page.locator("#add-profile form");
  await form.locator('input[name="name"]').fill("e2e profile");
  await form.locator('select[name="family"]').selectOption("esp32");
  await form.locator('input[name="env"]').fill("tasmota32");
  await form.locator('input[name="tasmota"]').fill("v15.0.1");
  await form.locator('input[name="user_config_override.h"]').setInputFiles({
    name: "user_config_override.h",
    mimeType: "text/plain",
    buffer: Buffer.from(`#define STA_SSID1 "home"\n#define STA_PASS1 "${secret}"\n`),
  });
  await form.getByRole("button", { name: "Add profile" }).click();

  // The list shows the profile with the file by name, size and checksum, never its content.
  const row = page.locator("#profiles tbody tr", { hasText: "e2e profile" });
  await expect(row).toBeVisible();
  await expect(row).toContainText("user_config_override.h");
  await expect(row).toContainText("Not built yet");
  await expect(page.locator("body")).not.toContainText(secret);

  await row.getByRole("link", { name: "e2e profile" }).click();
  await expect(page.locator("body")).not.toContainText(secret);
  await page.getByRole("button", { name: "Build", exact: true }).click();

  // The build page follows the build live and ends on its result, with the way to the image.
  await expect(page).toHaveURL(/\/firmware\/builder\/builds\/\d+$/);
  const build = page.locator("#build");
  await expect(build).toContainText("Built", { timeout: 90_000 });
  await expect(build).toContainText("devenv: fake build of env tasmota32");
  await expect(build).not.toContainText(secret);
  await expect(page.locator("#build[sse-connect]")).toHaveCount(0); // the last state holds no stream
  await build.getByRole("link", { name: "Update devices with it" }).click();

  await expect(page).toHaveURL(/\/updates\/new\?release=custom:/);
  const custom = page.locator(".upd-rel label.rcard", { hasText: "e2e profile" });
  await expect(custom).toContainText("Built: e2e profile (15.0.1)"); // a built image is named by its profile (#897)
  await expect(custom.locator("input")).toBeChecked();

  // The start and the profile are in the audit log.
  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("Start firmware build").first()).toBeVisible();
  await expect(page.locator("table.audittable").getByText("Add build profile").first()).toBeVisible();
});

// #821: the builder's tables get the table guards too (support/table-pages.ts, stack "builder"); this stack is the
// one with devenv's fake builder.
for (const { page: tp, width } of tablePageCases({ lamp: () => "" }, "builder")) {
  test(`table page ${tp.name}: table guards at ${width}px`, async ({ page }) => {
    test.setTimeout(240_000);
    await checkTablePage(page, app.url, tp, width);
  });
}
