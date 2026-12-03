import { test, expect } from "../support/fixtures";
import { App, startApp } from "../support/stack";
import { openSchedule } from "../support/nav";

// System settings page and the policy rule editor. The device networks and
// OIDC_CLIENT_ID are set by the environment (locked); everything else is stored in
// SQLite. Header authentication: header principals cannot confirm anything, so
// only settings without a step-up are changed here (the step-up paths are unit
// tested against the real handlers).
let app: App;
test.beforeAll(async () => {
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_OIDC_CLIENT_ID: "envclient",
    },
  });
});
test.afterAll(async () => {
  await app?.stop();
});

const operator = { "X-authentik-username": "olivia", "X-authentik-groups": "ops" };
const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

test("a setting changed on the page applies live: the scheduled scan starts without a restart", async ({ page }) => {
  await page.setExtraHTTPHeaders(operator);
  expect((await page.goto(app.url + "/settings/system"))?.status()).toBe(403);

  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/discovery/scan");
  await expect(page.getByText("No scan yet")).toBeVisible();

  await page.goto(app.url + "/settings/system");
  await page.getByRole("navigation", { name: "Settings sections" }).getByRole("link", { name: "Network & discovery", exact: true }).click(); // one section at a time
  await page.locator("input[name='v.DISCOVERY_SCAN']").check();
  await page.locator("textarea[name='v.DISCOVERY_SCAN_CIDRS']").fill("127.0.0.1/32");
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  // the page comes back on the tab that was saved, so the new values are what the person sees
  await expect(page.getByRole("navigation", { name: "Settings sections" }).getByRole("link", { name: "Network & discovery", exact: true })).toHaveAttribute("aria-current", "page");
  await expect(page.locator("input[name='v.DISCOVERY_SCAN']")).toBeChecked();

  // The schedule started a scan as "system" at once.
  await expect(async () => {
    await page.goto(app.url + "/discovery/scan");
    await expect(page.getByText(/^Last scan /)).toBeVisible(); // the scheduled scan ran
  }).toPass({ timeout: 20_000 });
  await page.goto(app.url + "/audit");
  await expect(page.locator("table.audittable").getByText("System settings").first()).toBeVisible();
});

test("a setting from the environment is locked, also against a forged request", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/settings/system?tab=signin"); // the locked fields live on this tab
  await expect(page.locator("input[name='v.OIDC_CLIENT_ID']")).toHaveCount(0);
  await expect(page.locator("[data-key='OIDC_CLIENT_ID']").getByText("Environment")).toBeVisible();
  await expect(page.locator("input[name='v.LISTEN']")).toHaveCount(0);

  const csrf = await page.locator("input[name=csrf]").first().inputValue();
  const forged = await page.request.post(app.url + "/settings/system", {
    headers: admin,
    form: { csrf, "v.OIDC_CLIENT_ID": "9" },
  });
  expect(forged.status()).toBe(403);
  const bootstrap = await page.request.post(app.url + "/settings/system", {
    headers: admin,
    form: { csrf, "v.LISTEN": ":1" },
  });
  expect(bootstrap.status()).toBe(400);
  await page.reload();
  await expect(page.locator("[data-key='OIDC_CLIENT_ID']").getByText("Environment")).toBeVisible();
});

test("policy rule editor: create via the setting picker, live preview, edit, revert", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/policy");
  await expect(page.getByText("No policy rules yet")).toBeVisible();

  await page.goto(app.url + "/policy/rules/new"); // the policy page's own New rule link moves with its rework

  await page.goto(app.url + "/policy/rules/new?command=SaveData");
  await expect(page).toHaveURL(/\/policy\/rules\/new\?command=SaveData$/);
  // The value control follows the setting: a number input for SaveData ...
  const command = page.locator("input[name='command']");
  const pick = async (name: string) => {
    // a command with an index range (SetOption) is a name and a number box: Change gives the text field back (#269)
    const change = page.getByRole("button", { name: "Change command" });
    if (await change.count()) {
      await change.click();
      await expect(page.locator("input#rule-command[name='command']")).toBeVisible();
      await expect(page.locator(".htmx-added, .htmx-settling")).toHaveCount(0);
    }
    await command.fill(name);
    await command.blur(); // the change event swaps the value control
  };
  await expect(page.locator("input[name='want'][type='number']")).toHaveAttribute("max", "3600");
  // ... a dropdown for an enum ...
  await pick("PowerOnState");
  await expect(page.locator("select[name='want'] option")).toHaveCount(7);
  // ... and an on/off choice for a SetOption.
  await pick("SetOption0");
  await expect(page.locator("input[type='radio'][name='want']")).toHaveCount(2);
  await pick("SaveData");
  await page.locator("input[name='want']").fill("0");
  await page.locator("input[name='name']").fill("Flash wear");
  await page.locator("#rule-scope > summary").click(); // Applies to is a closed fold (#1140)
  await page.locator("[data-scope] label.chip", { hasText: "ESP32 (any)" }).click();

  // The devices card updates while editing and stores nothing.
  await expect(page.locator("#rule-devices")).toContainText(/Device/);
  await page.locator("input[name='want']").fill("99999");
  await expect(page.locator("#rule-devices .ufield-err")).toBeVisible();
  await page.locator("input[name='want']").fill("0");
  await expect(page.locator("#rule-devices .ufield-err")).toHaveCount(0);

  await page.getByRole("button", { name: "Save rule" }).click();
  // Save ends the editor on the overview: the flash names the rule and its row is marked
  await expect(page).toHaveURL(/\/policy\?ok=saved&rule=r[a-z0-9]+$/);
  await expect(page.getByText("Rule “Flash wear” saved")).toBeVisible();
  const saved = page.locator("tr.is-saved");
  await expect(saved).toHaveCount(1);
  await expect(saved).toContainText("Flash wear");
  await expect(saved).toContainText("SaveData = 0");
  await expect(saved).toContainText("ESP32 (all variants)");

  // editing on the rule page keeps the address
  const ruleId = new URL(page.url()).searchParams.get("rule");
  const url = app.url + "/policy/rules/" + ruleId;
  await page.goto(url);
  await expect(page.locator("input[name='name']")).toHaveValue("Flash wear");
  await page.locator("input[name='want']").fill("1");
  await page.getByRole("button", { name: "Save rule" }).click();
  await expect(page).toHaveURL(app.url + "/policy?ok=saved&rule=" + ruleId);
  await expect(page.locator("tr.is-saved")).toContainText("SaveData = 1");

  // The History tab shows the newest version's change; reverting to the one before asks first.
  await page.goto(app.url + "/policy/history");
  await page.getByRole("button", { name: /^Revert to v/ }).click();
  await page.locator("dialog[open]").getByRole("button", { name: /^Revert to v/ }).click();
  await expect(page).toHaveURL(/\/policy\/history\?ok=reverted$/);
  await expect(page.getByText(/Reverted/)).toBeVisible();
  await page.goto(app.url + "/policy");
  await expect(page.locator("section#rules tbody tr", { hasText: "Flash wear" })).toContainText("SaveData = 0");

  // operators read, but cannot edit
  await page.setExtraHTTPHeaders(operator);
  await page.goto(app.url + "/policy");
  await expect(page.getByText("Flash wear").first()).toBeVisible();
  await expect(page.getByRole("link", { name: "New rule" })).toHaveCount(0);
  await expect(page.getByLabel(/^Actions for/)).toHaveCount(0);
  await page.goto(app.url + "/policy/history");
  await expect(page.locator("#history")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Revert to v/ })).toHaveCount(0);
});

// Why (N17): the log level is a UI setting now; the choice must be stored and shown again,
// so the admin sees which level runs (it applies live, unit tested in app).
test("log level: the chosen level is saved and shown again", async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/settings/system?tab=general");
  const debug = page.locator("input[name='v.LOG_LEVEL'][value='debug']");
  await expect(debug).not.toBeChecked();
  await page.locator("label", { has: debug }).click();
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  await page.goto(app.url + "/settings/system?tab=general");
  await expect(page.locator("input[name='v.LOG_LEVEL'][value='debug']")).toBeChecked();
  await expect(page.locator("input[name='v.LOG_LEVEL'][value='info']")).not.toBeChecked();
});

// Why (N19): the metrics switch must really close /metrics (404, not just a hidden link) and
// open it again without a restart.
test("metrics switch: off answers 404, on serves the metrics again", async ({ page, request }) => {
  expect((await request.get(app.url + "/metrics")).status(), "on by default").toBe(200);
  await page.setExtraHTTPHeaders(admin);
  const toggle = page.locator("[data-key='METRICS_ENABLED']");
  await page.goto(app.url + "/settings/system?tab=general");
  await expect(toggle.locator("input[type=checkbox]")).toBeChecked();
  await toggle.locator(".uswitch").click();
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  expect((await request.get(app.url + "/metrics")).status(), "switched off").toBe(404);
  await page.goto(app.url + "/settings/system?tab=general");
  await toggle.locator(".uswitch").click();
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  expect((await request.get(app.url + "/metrics")).status(), "switched on again").toBe(200);
});

// Why (#151): the scrape token is set on the page and applies to the next request. The test
// client is a loopback peer, which needs no token until one is set; then it needs the right one.
test("metrics token: set on the page it applies at once, resetting it opens the local scrape again", async ({ page, request }) => {
  await page.setExtraHTTPHeaders(admin);
  expect((await request.get(app.url + "/metrics")).status(), "no token yet: local scrape").toBe(200);
  await page.goto(app.url + "/settings/system?tab=general");
  await page.locator("input[name='v.METRICS_TOKEN']").fill("e2e-fake-scrape-token");
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  expect((await request.get(app.url + "/metrics")).status(), "token required now").toBe(401);
  const ok = await request.get(app.url + "/metrics", { headers: { Authorization: "Bearer e2e-fake-scrape-token" } });
  expect(ok.status(), "right token").toBe(200);
  await expect(page.locator("body")).not.toContainText("e2e-fake-scrape-token"); // write-only
  await page.locator("[data-key='METRICS_TOKEN'] label.srst").click();
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();
  expect((await request.get(app.url + "/metrics")).status(), "token removed").toBe(200);
});

// Why (N9): "Reset settings" puts every stored setting back to its default, but only after the
// admin confirmed it is them (it changes the broker, the networks and the sign-in at once).
// Header principals cannot confirm, so a local admin does it here.
test("reset settings: one confirmation, then the step-up, then the defaults", async ({ page }) => {
  app.cli(["user", "passwd", "--create", "--role", "admin", "resetter"], "e2e-fake-password-1\n");
  await page.setExtraHTTPHeaders({});
  await page.goto(app.url + "/login");
  await page.getByLabel("Username").fill("resetter");
  await page.getByLabel("Password").fill("e2e-fake-password-1");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();

  // a stored value to reset
  await page.goto(app.url + "/devices/backups");
  await openSchedule(page);
  await page.locator("input[name='v.BACKUP_KEEP']").fill("4");
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.getByText("Saved.")).toBeVisible();

  await page.goto(app.url + "/settings/system?tab=advanced");
  await page.getByRole("link", { name: "Reset settings", exact: true }).click();
  const confirm = page.locator("dialog#dlg-reset");
  await expect(confirm).toBeVisible();
  await expect(confirm).toContainText("Devices, backups and users are kept.");
  await confirm.getByRole("button", { name: "Reset settings" }).click();

  const stepup = page.locator("dialog#stepup");
  await expect(stepup).toBeVisible();
  await expect(stepup).toContainText("To reset all settings, TasmoFleet asks for your password once.");
  await stepup.getByLabel("Password").fill("e2e-fake-password-1");
  await stepup.getByRole("button", { name: "Confirm" }).click();
  await expect(page).toHaveURL(/tab=advanced/);

  await page.getByRole("link", { name: "Reset settings", exact: true }).click();
  await page.locator("dialog#dlg-reset").getByRole("button", { name: "Reset settings" }).click();
  await expect(page.getByText("All settings are back at their defaults.")).toBeVisible();
  await page.goto(app.url + "/devices/backups");
  await expect(page.locator("input[name='v.BACKUP_KEEP']")).toHaveValue("10");

  await page.goto(app.url + "/audit");
  await expect(page.getByText("Settings reset", { exact: true }).first()).toBeVisible();
});
