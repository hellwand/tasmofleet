import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// #104: "Refresh identity" swaps only the identity card, so the header, the breadcrumb and the
// page title kept the old name until a reload, and the list showed it too. After a good refresh
// all of them show the name the device reports now, with no reload.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  app = await startApp({
    env: { TASMOFLEET_AUTH_MODE: "header", TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32", TASMOFLEET_ADMIN_GROUPS: "adm" },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

test("a refreshed name shows in the header, breadcrumb, title and list without a reload", async ({ page }) => {
  await page.setExtraHTTPHeaders({ "X-authentik-username": "adam", "X-authentik-groups": "adm" });
  await page.goto(app.url + "/devices");
  const href = await page.getByRole("link", { name: "plug-4m", exact: true }).getAttribute("href");
  // a device still named after Tasmota's default DeviceName, whose device then reports another DeviceName
  await page.goto(app.url + href + "/edit");
  await page.locator("input[name=name]").fill("Tasmota");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Tasmota" })).toBeVisible();
  await page.goto(app.url + href);
  await page.getByRole("button", { name: "Refresh identity" }).click();
  await expect(page.getByText("Identity refreshed.")).toBeVisible();
  // the simulator reports its own DeviceName; the header must show the card's value, not "Tasmota"
  const reported = (await page.locator("#identity dt", { hasText: "Device name" }).locator("xpath=following-sibling::dd").innerText()).trim();
  expect(reported).not.toBe("Tasmota");
  const NEW = reported;
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(NEW);
  await expect(page.locator(".crumbs .crumb-here")).toHaveText(NEW);
  // the phone top bar (hidden on desktop) names the area, not the page, so a rename leaves it alone (#1079)
  await expect(page.locator("#ph-title")).toHaveText("Devices");
  await expect(page).toHaveTitle(NEW + " - TasmoFleet");
  await expect(page.locator(".devhd")).toHaveCount(1);
  // #110: the Restart confirmation names the device too
  await expect(page.locator("#dlg-restart-h")).toHaveText("Restart " + NEW + "?");

  await page.goto(app.url + "/devices");
  await expect(page.getByRole("link", { name: NEW, exact: true })).toBeVisible();
});

// #1333, #1404: a device that moved kept the address TasmoFleet uses in its header, and the header names the address the
// device reports next to it. Right after an edit the reading belongs to the old address, so the header must not set it
// against the new one (the note used to appear at once, with a reading made before the edit): the facts count as unknown
// until they are read at the new address. The simulator does not answer at 127.0.0.2, so no read follows here. The note
// itself (its direction, the link to Change the address) is checked by the unit tests of internal/web.
test("an edited address makes the reported address unknown instead of a mismatch", async ({ page }) => {
  await page.setExtraHTTPHeaders({ "X-authentik-username": "adam", "X-authentik-groups": "adm" });
  await page.goto(app.url + "/devices");
  const href = await page.getByRole("link", { name: "plug-4m-http", exact: true }).getAttribute("href");
  await page.goto(app.url + href);
  await page.getByRole("button", { name: "Refresh identity" }).click();
  await expect(page.getByText("Identity refreshed.")).toBeVisible();
  const note = page.locator("#devhd-moved");
  await expect(note).toHaveCount(0);
  const setAddress = async (a: string) => {
    await page.goto(app.url + href + "/edit");
    await page.locator("input[name=address]").fill(a);
    await page.getByRole("button", { name: "Save changes" }).click();
    await page.waitForURL(app.url + href + "**");
  };
  await page.goto(app.url + href + "/edit");
  const used = await page.locator("input[name=address]").inputValue();
  await setAddress(used.replace("127.0.0.1", "127.0.0.2"));
  for (const width of [1280, 375]) {
    await page.setViewportSize({ width, height: 800 });
    for (const tab of ["", "/backups"]) {
      await page.goto(app.url + href + tab);
      await expect(page.locator(".devhd")).toHaveCount(1);
      await expect(page.locator(".devhd")).toContainText("127.0.0.2");
      await expect(note, `${tab || "overview"} at ${width} px names a reading made at the old address`).toHaveCount(0);
    }
  }
  await setAddress(used);
  await page.goto(app.url + href);
  await expect(note).toHaveCount(0);
});
