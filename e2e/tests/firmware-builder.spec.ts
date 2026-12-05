import { test, expect } from "../support/fixtures";
import { App, Devenv, freePort, startApp, startDevenv } from "../support/stack";
import { RELEASE, chooseTasmota } from "../support/builder";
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
  await chooseTasmota(form, RELEASE);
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
  await expect(custom).toContainText("Built: e2e profile (16.1.0)"); // a built image is named by its profile (#897)
  await expect(custom.locator("input")).toBeChecked();

  // The start and the profile are in the audit log.
  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("Start firmware build").first()).toBeVisible();
  await expect(page.locator("table.audittable").getByText("Add build profile").first()).toBeVisible();
});

// #898: a profile can build the newest commit of Tasmota's development branch. The Tasmota field is a select of the
// releases and Development; the rebuild switch is for release profiles, so choosing Development hides it (but not
// while it is still on, so the person can turn it off). The image of a development build is named as one on the update
// page and is never preselected.
test("a development profile: build it, its source is shown, its image is labelled and not preselected", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/firmware/builder");
  const form = page.locator("#add-profile form");
  await form.locator('input[name="name"]').fill("dev profile");
  await form.locator('select[name="family"]').selectOption("esp32");
  await form.locator('input[name="env"]').fill("tasmota32");
  const field = form.locator('select[name="tasmota"]');
  await expect(field).toBeVisible(); // the release index is loaded, so the field is the select
  const follow = form.locator('input[name="follow_releases"]');
  const switchBox = form.locator(".bld-follow");
  await field.selectOption(RELEASE);
  await expect(switchBox).toBeVisible();
  await expect(follow).not.toBeChecked(); // off by default
  const toggle = () => switchBox.getByText("Rebuild for each new Tasmota release").click(); // the input sits under its switch
  await toggle();
  await expect(follow).toBeChecked();
  await field.selectOption("development");
  await expect(switchBox).toBeVisible(); // still on: it stays, so it can be turned off
  await toggle();
  await expect(follow).not.toBeChecked();
  await expect(switchBox).toBeHidden();
  await expect(form.locator(".bld-follow-dev")).toBeVisible();
  await form.locator('input[name="user_config_override.h"]').setInputFiles({ name: "user_config_override.h", mimeType: "text/plain", buffer: Buffer.from("// dev\n") });
  await form.getByRole("button", { name: "Add profile" }).click();

  const row = page.locator("#profiles tbody tr", { hasText: "dev profile" });
  await expect(row.locator("td[data-label=Tasmota] .tag")).toHaveText("Development");
  await row.getByRole("link", { name: "dev profile" }).click();
  await expect(page.getByText("Tasmota development branch, environment tasmota32.")).toHaveCount(0); // that is the build page's line
  await page.getByRole("button", { name: "Build", exact: true }).click();

  await expect(page).toHaveURL(/\/firmware\/builder\/builds\/\d+$/);
  const build = page.locator("#build");
  await expect(build).toContainText("Built", { timeout: 90_000 });
  await expect(page.getByText("Tasmota development branch, environment tasmota32.")).toBeVisible();
  await expect(build.locator("dt", { hasText: "Version" })).toBeVisible();
  await expect(build).toContainText("16.0.0.1");
  const commit = build.getByRole("link", { name: "0000000" });
  await expect(commit).toHaveAttribute("href", /^https:\/\/github\.com\/arendst\/Tasmota\/commit\/[0-9a-f]{40}$/);

  // Without the link of the build page nothing of the custom group is checked.
  await page.goto(app.url + "/updates/new");
  const card = page.locator(".upd-rel label.rcard", { hasText: "dev profile" });
  await expect(card).toContainText("Built (development): dev profile (16.0.0.1)");
  await expect(card.locator("input")).not.toBeChecked();
});

// #1049: an admin keeps the values many devices share in a shared part (broker, Wi-Fi, common defines) and builds a
// generated profile on it. The passwords are write-only: no page shows them. An image built before the shared part
// changed is marked outdated, and a shared part that a profile uses cannot be deleted, with a sentence saying why.
test("a generated profile on a shared part: build, edit the part, outdated, delete refused", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/firmware/builder");
  const mqttPass = "MQTT-PASSWORD-e2e-MARKER";
  const wifiPass = "WIFI-PASSWORD-e2e-shared-MARKER";

  const shared = page.locator("#add-shared form");
  await shared.locator('input[name="name"]').fill("e2e home");
  await shared.locator('input[name="mqtt_host"]').fill("broker.lan");
  await shared.locator('input[name="mqtt_port"]').fill("1883");
  await shared.locator('input[name="mqtt_user"]').fill("fleet");
  await shared.locator('input[name="mqtt_password"]').fill(mqttPass);
  await shared.locator('input[name="sta_ssid1"]').fill("Home");
  await shared.locator('input[name="sta_pass1"]').fill(wifiPass);
  await shared.locator('textarea[name="user_config_override.h"]').fill("#define USE_RULES_COMPRESSION\n");
  await shared.getByRole("button", { name: "Add shared part" }).click();
  const part = page.locator("#shared-parts tbody tr", { hasText: "e2e home" });
  await expect(part).toContainText("broker.lan");

  const gen = page.locator("#add-generated form");
  await gen.locator('input[name="name"]').fill("e2e generated");
  await gen.locator('select[name="shared"]').selectOption({ label: "e2e home" });
  await gen.locator('select[name="family"]').selectOption("esp32");
  await gen.locator('input[name="env"]').fill("tasmota32");
  await chooseTasmota(gen, RELEASE);
  await gen.locator('textarea[name="user_config_override.h"]').fill("#define USE_EXPRESSION\n");
  await gen.getByRole("button", { name: "Add generated profile" }).click();
  const row = page.locator("#profiles tbody tr", { hasText: "e2e generated" });
  await expect(row).toContainText("Generated from the shared part e2e home.");
  await expect(page.locator("body")).not.toContainText(mqttPass);

  await row.getByRole("link", { name: "e2e generated" }).click();
  await page.getByRole("button", { name: "Build", exact: true }).click();
  const build = page.locator("#build");
  await expect(build).toContainText("Built", { timeout: 90_000 });
  await expect(build).not.toContainText(mqttPass);
  await expect(build).not.toContainText(wifiPass);
  await build.getByRole("link", { name: "Back to the profile" }).click();
  await expect(page.locator("#bld-build")).not.toContainText("Outdated");

  // Edit the shared part: the build of the profile on it is outdated now.
  await page.goto(app.url + "/firmware/builder");
  await part.getByRole("link", { name: "e2e home" }).click();
  await expect(page.locator('input[name="mqtt_password"]')).toHaveValue("");
  await expect(page.locator('input[name="mqtt_password"]')).toHaveAttribute("placeholder", "Stored. Type a new one to replace it.");
  const change = page.locator("#change-shared form");
  await change.locator('input[name="mqtt_host"]').fill("broker2.lan");
  await change.getByRole("button", { name: "Save changes" }).click();
  await expect(page).toHaveURL(/ok=profile-saved/);
  for (const secret of [mqttPass, wifiPass]) await expect(page.locator("body")).not.toContainText(secret);
  await page.goto(app.url + "/firmware/builder");
  await expect(row).toContainText("Outdated: the profile or its shared part changed since the last successful build.");

  // The shared part is used, so its delete is refused with the reason and the profile that uses it.
  await part.getByRole("link", { name: "e2e home" }).click();
  await page.getByRole("link", { name: "Delete shared part" }).click();
  await page.getByRole("button", { name: "Delete shared part" }).click();
  await expect(page.getByRole("alert")).toContainText("The shared part e2e home is not deleted because the profile e2e generated uses it.");
  await page.goto(app.url + "/firmware/builder");
  await expect(part).toBeVisible();
});

// #821: the builder's tables get the table guards too (support/table-pages.ts, stack "builder"); this stack is the
// one with devenv's fake builder.
for (const { page: tp, width } of tablePageCases({ lamp: () => "" }, "builder")) {
  test(`table page ${tp.name}: table guards at ${width}px`, async ({ page }) => {
    test.setTimeout(240_000);
    await checkTablePage(page, app.url, tp, width);
  });
}
