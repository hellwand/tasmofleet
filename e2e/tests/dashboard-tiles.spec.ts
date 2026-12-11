import { test, expect } from "../support/fixtures";
import {
  App,
  Devenv,
  freePort,
  startApp,
  startDevenv,
  writeTasmoAdminDir,
} from "../support/stack";

// Every dashboard tile opens the device list narrowed to what it counts (?health=online,
// ?chip=outdated, ...). "All" must then be the way back to the whole fleet, with the filter gone from
// the URL too (v0.11.1 feedback 5: from the Online tile, All kept ?health=online and the list
// stayed narrowed, so a reload or a shared link showed a part of the fleet as "All").
let app: App;
let env: Devenv;
const adam = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_OPERATOR_GROUPS: "ops",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE:
        env.vars.DEVENV_UPSTREAM_GITHUB_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      // a policy makes the "Differs from policy" tile (and its chip) appear
      TASMOFLEET_POLICY_RULES: JSON.stringify([
        { command: "PowerOnState", want: "2", note: "e2e target" },
      ]),
    },
  });
  expect(
    app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]),
  ).toContain("created:");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const tiles = [
  "Online",
  "Offline",
  "Unknown",
  "Update available",
  "Differs from policy",
];

for (const tile of tiles) {
  test(`from the ${tile} tile, All shows the whole fleet and drops the filter from the URL`, async ({
    page,
  }) => {
    const total = Object.keys(env.devices).length;
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.setExtraHTTPHeaders(adam);
    await page.goto(app.url + "/");
    await page.locator("a.stat-tile").filter({ hasText: tile }).click();
    // the tile's filter is in force: it is in the URL and "All" is not the selected chip
    await expect(page).toHaveURL(/[?&](health|chip)=/);
    const all = page.locator(".dv-chips a.chip").filter({ hasText: /^All/ });
    await expect(all).not.toHaveAttribute("aria-current", "page");
    // a tile and the chip of the same name are one filter: the chip is the one marked, with the tile's number (#1132)
    if (["Online", "Offline", "Unknown"].includes(tile)) {
      const marked = page.locator(".dv-chips a.chip[aria-current=page]");
      await expect(marked).toHaveCount(1);
      await expect(marked.locator(".chip-l")).toHaveText(tile);
    }

    await all.click();
    await expect(page).not.toHaveURL(/[?&](health|chip)=/);
    await expect(all).toHaveAttribute("aria-current", "page");
    await expect(all.locator(".chip-n")).toHaveText(String(total));
    await expect(
      page.locator(
        "table[data-table=devices] tbody tr[data-id]",
      ),
    ).toHaveCount(total);
  });
}

// #438, #409: the "No backup" tile counts what the Backups page's No backup filter shows, links to it, and follows
// a backup that is taken while the dashboard is open (no reload).
test("the No backup tile opens the chip and drops when a backup is taken, without a reload", async ({
  page,
}) => {
  test.setTimeout(90_000);
  const total = Object.keys(env.devices).length;
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.setExtraHTTPHeaders(adam);
  await page.goto(app.url + "/");
  const tile = page.locator("a.stat-tile").filter({ hasText: "No backup" });
  await expect(tile.locator(".stat-value")).toHaveText(String(total));
  await expect(tile).toHaveAttribute("href", /\/devices\/backups\?filter=none$/);

  await page.getByRole("link", { name: "Devices", exact: true }).first().click();
  await page.getByRole("link", { name: "plug-4m", exact: true }).click();
  const id = page.url().match(/devices\/(\d+)/)![1];
  const csrf = await page.locator("input[name=csrf]").first().inputValue();
  await page.goto(app.url + "/");
  await page.evaluate(() => {
    const w = window as unknown as { __kept: number; __heard: number };
    w.__kept = 1;
    w.__heard = 0;
    // #dash must hear the backup event itself: in the fresh devenv a state change reloads the
    // dashboard about 200 ms after the backup anyway, so the tile dropping alone proves no trigger
    document.body.addEventListener("htmx:sseMessage", (e) => {
      const ev = (e as CustomEvent<MessageEvent>).detail;
      if ((e.target as Element).id === "dash" && ev.type === "backup") w.__heard++;
    });
  });
  const took = await page.request.post(`${app.url}/devices/${id}/backup`, {
    headers: adam,
    form: { csrf },
    maxRedirects: 0,
  });
  expect(took.status(), "backup taken").toBe(303);
  await expect(tile.locator(".stat-value")).toHaveText(String(total - 1), { timeout: 20_000 });
  expect(await page.evaluate(() => (window as unknown as { __kept: number }).__kept)).toBe(1);
  const heard = await page.evaluate(() => (window as unknown as { __heard: number }).__heard);
  expect(heard, "the dashboard heard the backup event").toBeGreaterThan(0);

  await tile.click();
  await expect(page).toHaveURL(/\/devices\/backups\?filter=none/);
  await expect(page.locator(".bk-table tbody tr")).toHaveCount(total - 1);
});

// Why (#1199): the expanded card with its progress is for a transaction that is still at work. A finished one, here a
// read-only Status 2 sent to one simulated device, is one compact row with the time it ran. The transaction is found by
// its id, because other specs may start transactions on the same fleet; no live swap is waited for: the page is loaded
// after the transaction ended.
test("a finished transaction is a compact row with a time on the dashboard, not the progress card", async ({
  page,
}) => {
  test.setTimeout(90_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.setExtraHTTPHeaders(adam);
  await page.goto(app.url + "/devices");
  const row = page.getByRole("row").filter({ hasText: "plug-4m-http" });
  await expect(row.getByText("Online", { exact: true })).toBeVisible({ timeout: 30_000 });
  await row.getByRole("checkbox").check();
  await page.locator("[data-bulkbar]").getByRole("button", { name: /Send command/ }).click();
  await page.getByRole("textbox", { name: "Command" }).fill("Status 2");
  await page.getByRole("button", { name: "Send to 1 device" }).click();
  await page.getByRole("button", { name: "Send to 1 device" }).click();
  await expect(page).toHaveURL(/\/devices\/bulk\/result\/\d+/);
  const batch = page.url().match(/bulk\/result\/(\d+)/)![1];
  await page.goto(`${app.url}/transactions/${batch}`);
  await expect(page.locator("#txn-state")).toHaveText("Succeeded", { timeout: 60_000 });

  await page.goto(app.url + "/");
  const mine = page.locator(`a[href$="/transactions/${batch}"]`);
  await expect(mine).toHaveCount(1);
  await expect(mine).toHaveClass(/txn-row/);
  await expect(mine.locator(".txn-when time")).toHaveAttribute("datetime", /^\d{4}-\d\d-\d\dT/);
  await expect(page.locator(`a.txn-card[href$="/transactions/${batch}"]`)).toHaveCount(0);
});

// Why (#1335): a lab device that is unplugged must not read as an incident. The Offline tile keeps its number and its
// link, and its hint says how many of those are production. The device is marked Lab on its Edit page and its plug is
// pulled (for good: the simulator has no way back, which is why this test is the last of the file and the fleet is
// this file's own); the dashboard, open and not reloaded, is then waited for. Marked production again, the same device
// is part of a plain "not reachable".
test("the Offline tile's hint splits a lab device from the production ones", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.setExtraHTTPHeaders(adam);
  await page.goto(app.url + "/devices");
  await page.getByRole("link", { name: "plug-4m", exact: true }).click();
  const edit = page.url().replace(/\/?$/, "") + "/edit";
  const setEnvironment = async (value: string) => {
    await page.goto(edit);
    await page.getByLabel("Environment").selectOption(value);
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page).not.toHaveURL(/\/edit/);
  };
  const offline = page.locator("a.stat-tile").filter({ hasText: "Offline" });
  await setEnvironment("lab");
  await page.goto(app.url + "/");
  const r = await fetch(env.vars.DEVENV_CONTROL_URL + "/device/plug-4m/off", { method: "POST" });
  expect(r.status, "plug pulled").toBe(204);
  await expect(offline.locator(".stat-hint")).toHaveText(/^\d+\sproduction · 1\sdevelopment or lab$/, { timeout: 60_000 });
  const n = Number(await offline.locator(".stat-value").innerText());
  await expect(offline.locator(".stat-hint")).toHaveText(`${n - 1}\u00a0production · 1\u00a0development or lab`);
  await expect(offline).toHaveAttribute("href", /\/devices\?health=offline$/);

  await setEnvironment("production");
  await page.goto(app.url + "/");
  await expect(offline.locator(".stat-value")).toHaveText(String(n));
  await expect(offline.locator(".stat-hint")).toHaveText("not reachable");
});
