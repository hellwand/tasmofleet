import { test, expect } from "../support/fixtures";
import { aclNotice, aclShots } from "../support/aclshots";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

// Restore over MQTT (0.20.0, #79): mq-esp32 is a simulated device whose HTTP port refuses every
// connection but which is on the broker. The app runs WITHOUT a firmware listener, so the only way
// to restore is FileUpload; the backup it restores comes over FileDownload.
test.describe("restore over MQTT", () => {
  let mqApp: App;
  let mqEnv: Devenv;
  test.beforeAll(async () => {
    mqEnv = await startDevenv(["-only-mqtt-transport"]);
    mqApp = await startApp({
      env: {
        TASMOFLEET_AUTH_MODE: "header",
        TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
        TASMOFLEET_OPERATOR_GROUPS: "ops",
        TASMOFLEET_ADMIN_GROUPS: "adm",
        TASMOFLEET_MQTT_URL: mqEnv.vars.TASMOFLEET_MQTT_URL,
        TASMOFLEET_POLL_INTERVAL: "5s",
      },
    });
    const only = { "mq-esp32": mqEnv.devices["mq-esp32"], "mq-esp8266-1m": mqEnv.devices["mq-esp8266-1m"] };
    mqApp.cli(["import", "tasmoadmin", writeTasmoAdminDir(only)]);
  });
  test.afterAll(async () => {
    await mqApp?.stop();
    await mqEnv?.stop();
  });

  test("restore over MQTT on a device HTTP cannot reach", { tag: "@core" }, async ({ page }) => {
    test.setTimeout(300_000);
    await page.setExtraHTTPHeaders(admin);
    await page.goto(mqApp.url + "/devices");
    await expect(page.getByRole("row").filter({ hasText: "mq-esp32" }).getByText("Online", { exact: true })).toBeVisible({ timeout: 30_000 });
    await page.getByRole("link", { name: "mq-esp32", exact: true }).click();
    const devicePath = new URL(page.url()).pathname;

    // the device's MQTT password: both the backup and the restore need it
    await page.goto(mqApp.url + devicePath + "/edit");
    await page.getByRole("combobox", { name: "MQTT password" }).selectOption("own");
    await page.getByLabel("Own MQTT password").fill("devenv-fake-mqtt-password");
    await page.getByRole("button", { name: "Save changes" }).click();

    // The group topics of all devices are read shortly after start; until then MQTT transfers are refused with the reason.
    await expect(async () => {
      await page.goto(mqApp.url + devicePath);
      await page.getByRole("button", { name: "Back up", exact: true }).click();
      await expect(page.getByText(/Backup taken over MQTT/)).toBeVisible({ timeout: 5_000 });
    }).toPass({ timeout: 180_000, intervals: [5_000] });

    await page.goto(mqApp.url + devicePath + "/backups");
    await page.getByRole("link", { name: "Restore…", exact: true }).first().click();
    await expect(page.getByRole("heading", { name: "Restore backup" })).toBeVisible();
    // the page names the path, and it is not the HTTP download
    await expect(page.locator(".rs-more")).toContainText("MQTT");
    await aclShots(page, "restore-confirm");
    await expect(page.locator(".rs-broker")).toContainText("MQTT broker");
    // #1078: the confirmation of a restore over MQTT states the broker's reach in a line outside the fold, without the notice
    await expect(page.locator(".rs-broker")).toContainText("without a broker ACL that is every client of the broker");
    await expect(aclNotice(page)).toHaveCount(0);
    await page.getByLabel("Replace the settings and restart").check();
    await page.getByLabel(/belongs to the same chip family/).check();
    await page.getByRole("button", { name: "Restore backup" }).click();
    await expect(page).toHaveURL(/\/restores\/\d+$/);
    await expect(page.locator("#restore-status")).toContainText("Restore finished.", { timeout: 120_000 });
    await expect(page.locator("#restore-status")).toContainText("uploaded over MQTT");
    await expect(page.locator("#restore-status .rs-step.is-done")).toHaveCount(4); // no files in this backup: no "Write the files" step

    // the device password never reaches the audit log
    const audit = await page.request.get(mqApp.url + "/audit", { headers: admin });
    const text = await audit.text();
    expect(text).toContain("restore.finish");
    expect(text).not.toContain("devenv-fake-mqtt-password");
  });
});
