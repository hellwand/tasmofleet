import { test, expect } from "../support/fixtures";
import { sendToDevices } from "../support/updates";
import type { Page } from "@playwright/test";
import { App, Devenv, freePort, startApp, startDevenv, writeTasmoAdminDir } from "../support/stack";

// The page of one job (Activity) with a list long enough to scroll: selecting a row, opening on a lower row and the
// list's sticky head (#1243, #1147). A fleet of sixteen devices; the short transactions of updates-pages.spec.ts do not scroll.
let app: App;
let env: Devenv;
test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv(["-fleet-size", "16"]);
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
      TASMOFLEET_AUTH_MODE: "header",
      TASMOFLEET_TRUSTED_PROXIES: "127.0.0.1/32",
      TASMOFLEET_ADMIN_GROUPS: "adm",
      TASMOFLEET_POLL_INTERVAL: "5s",
    },
  });
  expect(app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)])).toContain("created:");
});
test.afterAll(async () => {
  await app?.stop();
  await env?.stop();
});

const admin = { "X-authentik-username": "adam", "X-authentik-groups": "adm" };

/** manyRows sends a command to a dozen devices and leaves the page at the transaction with its rows; short viewport, so the list scrolls. */
async function manyRows(page: Page, width: number, height: number): Promise<number> {
  await page.setViewportSize({ width: 1280, height: 900 }); // the device list is a table here, cards on a phone
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/devices");
  const online = page.getByRole("row").filter({ has: page.getByText("Online", { exact: true }) });
  await expect.poll(() => online.count(), { timeout: 60_000 }).toBeGreaterThanOrEqual(10);
  const names = (await online.locator("th a, td a").evaluateAll((as) => as.map((a) => a.textContent?.trim() ?? ""))).filter((n) => /^[a-z0-9-]+$/.test(n));
  await sendToDevices(page, app.url, [...new Set(names)].slice(0, 10), /succeeded/); // a device of the fleet refuses the command: the page then opens on its failed row
  await page.setViewportSize({ width, height });
  const n = await page.locator(".upd-row").count();
  expect(n, "enough rows for the page to scroll").toBeGreaterThanOrEqual(8);
  return n;
}

/** visibleRow is the index of a row that lies whole between the sticky parts and the bottom of the window, past the first rows. */
async function visibleRow(page: Page): Promise<number> {
  return page.evaluate(() => {
    const rows = [...document.querySelectorAll(".upd-row")];
    const top = Math.max(document.querySelector("header")?.getBoundingClientRect().bottom ?? 0, document.getElementById("txn-top")!.getBoundingClientRect().bottom);
    const i = rows.findIndex((r, k) => k > 1 && r.getBoundingClientRect().top > top + 4 && r.getBoundingClientRect().bottom < window.innerHeight - 4);
    return i;
  });
}

// Why (#1243): a click on a row opened its log with a full page load, to the top of the page: the row was out of view
// and it was unclear which one was selected. It is no navigation now: the address follows (?job=), the log and the
// highlighted row change, and the page stays where it is.
for (const vp of [{ width: 1280, height: 520 }, { width: 375, height: 700 }]) {
  test(`selecting a row of a long list keeps the page where it is at ${vp.width} px`, async ({ page }) => {
    test.setTimeout(120_000);
    await manyRows(page, vp.width, vp.height);
    await page.evaluate(() => window.scrollTo(0, 260));
    const k = await visibleRow(page);
    expect(k, "a row in view to click").toBeGreaterThan(1);
    const row = page.locator(".upd-row").nth(k);
    const id = await row.getAttribute("id");
    const name = (await row.locator(".upd-row-name").innerText()).trim();
    await page.evaluate(() => ((window as unknown as { __same: number }).__same = 1)); // gone after a page load
    const before = await page.evaluate((i) => ({ y: window.scrollY, top: document.getElementById(i)!.getBoundingClientRect().top }), id!);
    await row.click({ position: { x: 4, y: 4 } }); // the row's corner: the name is its own link
    await expect(page.locator("#log-h")).toHaveText(`Log · ${name}`);
    await expect(page).toHaveURL(new RegExp(`\\?job=${id!.replace("job-", "")}$`));
    await expect(page.locator(`#${id}`)).toHaveAttribute("aria-current", "true");
    await expect(page.locator(".upd-row[aria-current=true]")).toHaveCount(1);
    await page.waitForTimeout(300);
    const after = await page.evaluate((i) => ({ y: window.scrollY, top: document.getElementById(i)!.getBoundingClientRect().top, same: (window as unknown as { __same?: number }).__same }), id!);
    expect(after.same, "the page was not loaded again").toBe(1);
    if (vp.width >= 720) expect(after.y, "the page did not scroll").toBe(before.y);
    expect(Math.abs(after.top - before.top), "the row stays where the person clicked it").toBeLessThanOrEqual(1);
    // the log stands directly under the selected row on a phone, in the right column beside the list from 45rem
    const box = await page.evaluate((i) => {
      const r = document.getElementById(i)!.getBoundingClientRect();
      const l = document.querySelector(".upd-log")!.getBoundingClientRect();
      return { rowBottom: r.bottom, rowRight: r.right, logTop: l.top, logLeft: l.left };
    }, id!);
    if (vp.width < 720) expect(box.logTop - box.rowBottom, "the log opens directly under its row").toBeLessThan(40);
    else expect(box.logLeft, "the log is beside the list").toBeGreaterThanOrEqual(box.rowRight);
  });
}

// Why (#1243): on a running transaction a refresh (the 3 s poll, an SSE event) is nearly always in flight when a row is
// clicked. The click's own request replaces it (hx-sync), and the aborted request ends too: that must not end the click's
// scroll anchor, or the row jumps by the height of the log that stood above it when the answer arrives.
test("a click while a refresh is in flight still keeps the row where it was clicked, on a phone", async ({ page }) => {
  test.setTimeout(120_000);
  await manyRows(page, 375, 700);
  // the log stands under the first row; the row to click lies below it, so that its log leaving from above moves the row
  await page.locator(".upd-row").first().click({ position: { x: 4, y: 4 } });
  await expect(page.locator(".upd-row").first()).toHaveAttribute("aria-current", "true");
  const row = page.locator(".upd-row").nth(3);
  const id = (await row.getAttribute("id"))!;
  await row.scrollIntoViewIfNeeded();
  await page.waitForTimeout(300);
  let held = 0;
  await page.route(/\/transactions\/\d+\/live/, async (route) => {
    if (held++ === 0) await new Promise((r) => setTimeout(r, 1500)); // the refresh that is in flight at the click
    await route.continue();
  });
  const before = await page.evaluate((i) => document.getElementById(i)!.getBoundingClientRect().top, id);
  await page.evaluate(() => (window as unknown as { htmx: { trigger(e: Element, n: string): void } }).htmx.trigger(document.getElementById("txn")!, "sse:resync"));
  await row.click({ position: { x: 4, y: 4 } });
  await expect(page.locator(`#${id}[aria-current=true]`)).toHaveCount(1);
  await page.waitForTimeout(2000); // the held answer has come and gone
  const after = await page.evaluate((i) => document.getElementById(i)!.getBoundingClientRect().top, id);
  expect(held, "the refresh was in flight when the row was clicked").toBeGreaterThanOrEqual(2);
  expect(Math.abs(after - before), "the row stays where the person clicked it").toBeLessThanOrEqual(1);
});

// Why (#1243): a page opened on a log (the failed device's link, Back from the device, a reload) shows the row that
// is selected, not the top of a list whose selection is below the fold.
test("a page opened on a lower row shows that row", async ({ page }) => {
  test.setTimeout(120_000);
  await manyRows(page, 1280, 480);
  const last = page.locator(".upd-row").last();
  const id = (await last.getAttribute("id"))!;
  await page.goto(page.url().replace(/\?.*$/, "") + "?job=" + id.replace("job-", ""));
  await expect(page.locator(`#${id}[aria-current=true]`)).toBeInViewport({ ratio: 1 });
});

// Why (#1243): the list's head (title and New update) went out of view with the first scroll. It stays under the
// sticky header, like the head of a transaction.
test("the Activity list's head stays in view while the list scrolls", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 280 });
  await page.setExtraHTTPHeaders(admin);
  await page.goto(app.url + "/transactions");
  await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
  const scrolled = await page.evaluate(() => window.scrollY);
  expect(scrolled, "the page scrolls").toBeGreaterThan(50);
  const h1 = await page.evaluate(() => ({ top: document.querySelector("h1")!.getBoundingClientRect().top, bottom: document.querySelector("h1")!.getBoundingClientRect().bottom, header: document.querySelector("header")!.getBoundingClientRect().bottom, h: window.innerHeight }));
  expect(h1.top).toBeGreaterThanOrEqual(h1.header - 1);
  expect(h1.bottom).toBeLessThanOrEqual(h1.h);
});

