import { test, expect } from "../support/fixtures";
import { App, Devenv, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// Config restore through the device's own restore upload (GET /rs, POST /u2; #430), against
// a simulated device: backup, restore with confirmation, wait for the reboot,
// automatic verification. The decoder is off here, so verification compares
// the dumps byte for byte. No firmware listener is configured: a restore needs none.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  env = await startDevenv();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

test("admin restores a backup; the job ends verified", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(120_000);
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "plug-4m", exact: true }).click();
  await page.getByRole("button", { name: "Back up", exact: true }).click(); // the device header's button
  await expect(page.getByText(/Backup taken/).first()).toBeVisible({ timeout: 30_000 });

  await page.locator("nav.utabs").getByRole("link", { name: "Backups" }).click();
  await page.getByRole("link", { name: "Restore…", exact: true }).first().click();
  await expect(page.getByRole("heading", { name: "Restore backup" })).toBeVisible();
  await expect(page.getByText(/^plug-4m · backup from/)).toBeVisible();

  // #1128: with JavaScript the button waits for the ticks. The decoder is off here, so the chip family cannot be checked
  // and has a box of its own beside the one "Replace the settings and restart".
  const go = page.getByRole("button", { name: "Restore backup" });
  const ack = page.getByLabel("Replace the settings and restart");
  const family = page.getByLabel(/belongs to the same chip family as plug-4m/);
  await expect(go).toBeDisabled();
  await ack.check();
  await expect(go).toBeDisabled();
  await family.check();
  await expect(go).toBeEnabled();
  await ack.uncheck();
  await expect(go).toBeDisabled();
  await ack.check();
  await go.click();
  await expect(page.getByRole("heading", { name: "Restore backup" })).toBeVisible();
  await expect(page).toHaveURL(/\/restores\/\d+$/);
  await expect(page.locator("#restore-status")).toContainText("Restore finished.", { timeout: 90_000 });
  await expect(page.locator("#restore-status")).toContainText("Verified");
  // every step that applies is ticked off: this backup holds no files, so there is no "Write the files" step
  await expect(page.locator("#restore-status .rs-step.is-done")).toHaveCount(4);
  await expect(page.locator("#restore-status")).not.toContainText("Write the files");
});

// Without JavaScript the button cannot wait for the ticks, so the server refuses a post and the page says which box is
// missing and puts the focus on it (#1128). The refusal never starts anything: the consent is the tick, not the button.
test("without JavaScript a refused restore post focuses the first box that is not ticked", async ({ browser }) => {
  const ctx = await browser.newContext({ javaScriptEnabled: false, extraHTTPHeaders: admin });
  const page = await ctx.newPage();
  try {
    await page.goto(app.url + "/devices");
    await page.getByRole("link", { name: "plug-4m", exact: true }).click();
    await page.locator("nav.utabs").getByRole("link", { name: "Backups" }).click();
    await page.getByRole("link", { name: "Restore…", exact: true }).first().click();
    const go = page.getByRole("button", { name: "Restore backup" });
    const ack = page.getByLabel("Replace the settings and restart");
    const family = page.getByLabel(/belongs to the same chip family as plug-4m/);
    await expect(go).toBeEnabled();

    await go.click();
    await expect(page.getByText("Tick the box to confirm.", { exact: true })).toBeVisible();
    await expect(page.getByText("Tick the box to confirm the chip family.")).toBeVisible();
    await expect(family).toBeFocused(); // the first box on the page, above the confirm box
    await expect(ack).toHaveAttribute("aria-invalid", "true");

    await ack.check();
    await go.click();
    await expect(page.getByText("Tick the box to confirm the chip family.")).toBeVisible();
    await expect(family).toBeFocused();
    await expect(ack).toBeChecked(); // the tick the person gave stays
    await expect(page).not.toHaveURL(/\/restores\/\d+$/);
  } finally {
    await ctx.close();
  }
});

test("operators cannot restore or delete backups", { tag: "@core" }, async ({ page, request }) => {
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "plug-4m", exact: true }).click();
  await page.locator("nav.utabs").getByRole("link", { name: "Backups" }).click();
  await expect(page.getByRole("link", { name: /^Restore/ })).toHaveCount(0);
  await expect(page.locator(".bk-acts a")).toHaveCount(0); // no download, restore or delete for operators
  const r = await request.get(app.url + "/backups/1/restore", { headers: operator, maxRedirects: 0 });
  expect(r.status()).toBe(403);
});
