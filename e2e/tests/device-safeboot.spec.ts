import { mkdirSync } from "node:fs";
import type { Page } from "@playwright/test";
import { test, expect } from "../support/fixtures";
import { switchBootPartition } from "../support/seed";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// #1328: a device on its safeboot image is said so on its page, what cannot work there is greyed out with the reason, and
// everything comes back when the device runs its app again. The stored identity of the device stays regular the whole time
// (an identity read from limited firmware is never stored): the page follows what the app saw of the device's INFO1, so this
// is the proof that Deps.FirmwareVariant is wired. SAFEBOOT_SHOTS=<dir> keeps screenshots (375 and 1280, light and dark).
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };
const name = "esp32-safeboot-layout";
const shots = process.env.SAFEBOOT_SHOTS;
let app: App;
let env: Devenv;
let id = "";

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

async function open(page: Page, rest = ""): Promise<void> {
  await page.setExtraHTTPHeaders(adam);
  if (!id) {
    await page.goto(app.url + "/devices");
    await page.getByRole("link", { name, exact: true }).click();
    id = page.url().match(/devices\/(\d+)/)![1];
  }
  await page.goto(`${app.url}/devices/${id}${rest}`);
}

/**
 * waitForVariant reloads the device page until TasmoFleet has seen the image the device runs now. The INFO1 the device
 * publishes on its first MQTT connection after the boot names the image (a device on limited firmware reports no MAC, so a
 * probe cannot), and that is the same evidence a real device gives.
 */
async function waitForVariant(page: Page, limited: boolean): Promise<void> {
  await expect
    .poll(
      async () => {
        await open(page);
        return await page.locator("#devhd .bdg", { hasText: "Safeboot" }).count();
      },
      { timeout: 60_000, intervals: [1000] },
    )
    .toBe(limited ? 1 : 0);
}

/**
 * watchForReboot polls the device's root page until a request finds the port closed (the simulated device closes it for
 * the whole reboot gap, about 350 ms at this time scale) and true; false when none did within 20 s.
 */
async function watchForReboot(addr: string): Promise<boolean> {
  const end = Date.now() + 20_000;
  while (Date.now() < end) {
    try {
      await fetch(`http://${addr}/`, { signal: AbortSignal.timeout(1000) });
    } catch {
      return true;
    }
    await new Promise((ok) => setTimeout(ok, 25));
  }
  return false;
}

async function shoot(page: Page, label: string): Promise<void> {
  if (!shots) return;
  mkdirSync(shots, { recursive: true });
  for (const [w, h] of [[1280, 900], [375, 800]] as const) {
    for (const scheme of ["light", "dark"] as const) {
      await page.setViewportSize({ width: w, height: h });
      await page.emulateMedia({ colorScheme: scheme });
      await page.screenshot({ path: `${shots}/${label}-${w}-${scheme}.png`, fullPage: true });
    }
  }
  await page.setViewportSize({ width: 1280, height: 900 });
}

test("a device in safeboot says so, greys what cannot work and comes back with its app", async ({ page }) => {
  test.setTimeout(150_000);
  await open(page);
  await shoot(page, "overview-regular");
  await switchBootPartition(env.devices[name].addr, "fct");
  await waitForVariant(page, true);
  const head = page.locator("#devhd");
  await expect(head.locator(".bdg", { hasText: "Safeboot" })).toBeVisible();
  await expect(head.locator(".devhd-meta")).not.toContainText("(safeboot)"); // the version was read from the app, no suffix is invented
  await expect(page.locator("#dev-limited")).toContainText("This device runs its safeboot firmware.");
  await expect(page.locator("#dev-limited")).toContainText("Restarting from TasmoFleet starts safeboot again");
  await expect(page.locator("#dev-limited")).toContainText("Restart in the device's own web UI switches back to the normal firmware if it is intact");
  const why = "Not available while the device runs safeboot firmware";
  for (const tab of ["Settings", "Changes"]) {
    const t = page.locator(`.utabs [aria-disabled=true]`, { hasText: tab });
    await expect(t).toHaveAttribute("title", why);
  }
  await expect(page.getByRole("button", { name: "Back up", exact: true })).toHaveAttribute("aria-disabled", "true");
  await expect(page.locator("#devhd-why")).toContainText(why);
  await expect(page.getByRole("link", { name: "Console", exact: true })).toBeVisible();
  await expect(page.locator(".utabs").getByRole("link", { name: "Replace device", exact: true })).toBeVisible(); // it never contacts the old device
  await expect(page.getByRole("link", { name: "Restart", exact: true })).toBeVisible();
  await shoot(page, "overview-safeboot");

  // Restart must reach the device (#1395): the stored identity
  // is regular, Status 5 answers Unknown, and the MAC check once refused it ("could not be shown to be"). The device's
  // port closes while it reboots: that is the proof it restarted, not only that the link is there.
  const reboot = watchForReboot(env.devices[name].addr);
  await page.getByRole("link", { name: "Restart", exact: true }).click();
  await page.locator("dialog[open]").getByRole("button", { name: "Restart device", exact: true }).click();
  await expect(page.getByText("Restart sent.")).toBeVisible();
  expect(await reboot, "the device never restarted").toBe(true);
  const addr = env.devices[name].addr;
  await expect // the TasmoFleet Restart (Restart 1) changes no partition, so safeboot starts again
    .poll(async () => (await fetch(`http://${addr}/`).then((r) => r.text()).catch(() => "")).includes("MINIMAL firmware"), { timeout: 30_000 })
    .toBe(true);

  // the direct URL sends nothing to the device and says why
  const settings = await page.request.get(`${app.url}/devices/${id}/settings`, { headers: adam });
  expect(settings.status()).toBe(409);
  expect(await settings.text()).toContain("runs safeboot firmware");
  await page.goto(`${app.url}/devices/${id}/settings`);
  // the whole sentence reads to its end and the way on is the device page (#1476)
  await expect(page.locator("main")).toContainText("Its settings can be changed once the normal firmware is back.");
  await expect(page.getByRole("link", { name: `Back to ${name}` })).toHaveAttribute("href", /\/devices\/\d+$/);
  await shoot(page, "settings-safeboot");
  await open(page, "/backups");
  await shoot(page, "backups-safeboot");
  await open(page, "/console");
  await expect(page.getByText("Safeboot knows only a few commands.")).toBeVisible();

  // the app is back: the next INFO1 lifts every mark
  await switchBootPartition(env.devices[name].addr, "ota");
  await waitForVariant(page, false);
  await expect(page.locator("#dev-limited")).toHaveCount(0);
  await expect(page.locator(".utabs [aria-disabled=true]")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Back up", exact: true })).not.toHaveAttribute("aria-disabled", "true");
});
