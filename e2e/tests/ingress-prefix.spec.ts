import { randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import type { Server } from "node:http";
import { test, expect } from "../support/fixtures";
import { gotoNav } from "../support/nav";
import { App, Devenv, freePort, startApp, startDevenv, startIngressProxy, writeTasmoAdminDir } from "../support/stack";

// Home Assistant serves the app under /api/hassio_ingress/<token>, and the token differs per app and per
// Supervisor (#443). Every URL the app writes into a page, every redirect, every stream and every upload has
// to stay under it: Home Assistant answers a request outside the prefix with its own 404, and the user sees a
// dead sidebar entry, not an error of TasmoFleet. The stand-in proxy of the specs answers 404 outside the prefix
// the same way. The prefix here is random per run, so a link built from a fixed path, from the token of another
// spec or from "/" cannot pass by luck.
//
// The parts that guard what the ingress core already does (links, redirects, forms) pass on a correct core; they
// fail as soon as one page writes a root-relative URL. The stream-end part guards the core's rule that a Home
// Assistant stream ends at every recheck (events.go: Recheck of a Home Assistant user always fails) and the browser
// reconnects: a tab must not lose its selection or show a banner for it.
let app: App;
let env: Devenv;
let proxy: Server;
let base: string; // the proxy's URL including the prefix
let prefix: string;
let origin: string;

const admin = { "X-Test-HA-User-Id": "8f3c2a", "X-Test-HA-Name": "Anna Admin", "X-Test-HA-Groups": "system-users,system-admin" };
// the Supervisor's tokens are 32 random bytes, URL-safe base64: the alphabet has "-" and "_"
const randomPrefix = () => `/api/hassio_ingress/${randomBytes(32).toString("base64url")}`;

test.beforeAll(async () => {
  test.setTimeout(120_000);
  env = await startDevenv();
  const ingressPort = await freePort();
  const fwPort = await freePort();
  app = await startApp({
    env: {
      TASMOFLEET_ALLOW_INSECURE_HTTP: "true",
      TASMOFLEET_INGRESS_LISTEN: `127.0.0.1:${ingressPort}`,
      TASMOFLEET_INGRESS_PEER: "127.0.0.2",
      TASMOFLEET_MQTT_URL: env.vars.TASMOFLEET_MQTT_URL,
      TASMOFLEET_POLL_INTERVAL: "1s", // a health event per device and second: the stream has something to say
      TASMOFLEET_FIRMWARE_UPSTREAM_OVERRIDE: env.vars.DEVENV_UPSTREAM_URL,
      TASMOFLEET_FIRMWARE_LISTEN: `127.0.0.1:${fwPort}`,
      TASMOFLEET_FIRMWARE_BASE_URL: `http://127.0.0.1:${fwPort}`,
    },
  });
  app.cli(["import", "tasmoadmin", writeTasmoAdminDir(env.devices)]);
  prefix = randomPrefix();
  ({ url: base, server: proxy } = await startIngressProxy(`http://127.0.0.1:${ingressPort}`, prefix));
  origin = new URL(base).origin;
});
test.afterAll(async () => {
  proxy?.close();
  await app?.stop();
  await env?.stop();
});

/** underPrefix collects what a page asked for outside the prefix (the proxy would have answered 404) and every error status. */
function watch(page: Page) {
  const outside: string[] = [];
  const failed: string[] = [];
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (u.origin === origin && u.pathname !== prefix && !u.pathname.startsWith(prefix + "/")) outside.push(`${r.method()} ${u.pathname}`);
  });
  page.on("response", (r) => {
    if (new URL(r.url()).origin === origin && r.status() >= 400) failed.push(`${r.status()} ${r.request().method()} ${new URL(r.url()).pathname.slice(prefix.length)}`);
  });
  return { outside, failed };
}

const upload = (name: string, n: number) => ({ name, mimeType: "application/octet-stream", buffer: Buffer.alloc(n, 0x55) });

// Why: every sidebar click of a Home Assistant user goes through the Supervisor; a single link without the
// prefix opens Home Assistant's own 404 inside the app's frame.
test("navigation, links and the stylesheet stay under a random ingress prefix", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  const seen = watch(page);
  await page.goto(base + "/");
  await expect(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
  for (const [group, name, path, heading] of [
    ["Devices", "List", "devices", "Devices"],
    ["Updates", "Activity", "transactions", "Activity"],
    ["Updates", "Firmware", "firmware", "Firmware"],
    ["System", "Audit log", "audit", "Audit log"],
    ["System", "About", "about", "About"],
  ]) {
    await gotoNav(page, group, name);
    await expect(page).toHaveURL(new RegExp(`${prefix}/${path}$`));
    await expect(page.getByRole("heading", { name: heading, exact: true })).toBeVisible();
  }
  const hrefs = await page.locator("a[href]").evaluateAll((els) => els.map((e) => e.getAttribute("href")!));
  for (const h of hrefs.filter((h) => h !== "#main")) expect(h.startsWith(prefix + "/") || h.startsWith("http"), h).toBeTruthy();
  expect(seen.outside, "requests outside the ingress prefix").toEqual([]);
  expect(seen.failed, "error responses").toEqual([]);
});

// Why: the live updates are the app's second half. The stream URL, the "since" resume and the swapped fragments'
// own links must all carry the prefix, or the page looks fine and never updates.
test("the live stream opens under the prefix and updates the device list", { tag: "@core" }, async ({ page }) => {
  await page.setExtraHTTPHeaders(admin);
  const seen = watch(page);
  const streams: string[] = [];
  page.on("request", (r) => {
    if (/\/events\b/.test(new URL(r.url()).pathname)) streams.push(new URL(r.url()).pathname);
  });
  await page.addInitScript(() => {
    const w = window as unknown as { __msgs: number; __swaps: number };
    w.__msgs = 0;
    w.__swaps = 0;
    window.addEventListener("htmx:sseBeforeMessage", (e) => {
      if ((e.target as Element).matches?.("table [sse-swap]")) w.__msgs++;
    }, true);
    window.addEventListener("htmx:afterSwap", (e) => {
      if ((e.target as Element).matches?.("table [sse-swap]")) w.__swaps++;
    }, true);
  });
  await page.goto(base + "/devices");
  await expect(page.locator("html")).toHaveAttribute("data-live", "live", { timeout: 20_000 });
  await expect.poll(() => page.evaluate(() => (window as unknown as { __msgs: number }).__msgs), { timeout: 30_000 }).toBeGreaterThanOrEqual(5);
  await expect.poll(() => page.evaluate(() => (window as unknown as { __swaps: number }).__swaps), { timeout: 30_000 }).toBeGreaterThan(0);
  expect(streams.length).toBeGreaterThan(0);
  for (const s of streams) expect(s.startsWith(prefix + "/"), s).toBe(true);
  expect(seen.outside, "requests outside the ingress prefix").toEqual([]);
  expect(seen.failed, "error responses").toEqual([]);
});

// Why: an HTMX request and a plain form post take the URL of their element; a download is a link the browser
// follows itself. The row menu's "Back up now" is an HTMX post, the archive of its files a download, and an
// admin who gets a 404 there loses a backup without a word.
test("an HTMX post and a backup download stay under the prefix", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  const seen = watch(page);
  await page.goto(base + "/devices");
  const row = page.locator("table[data-table=devices] tbody tr").filter({ hasText: "esp32-dimmer" });
  await row.locator("details.rowmenu > summary").click();
  const posted = page.waitForResponse((r) => r.request().method() === "POST" && /\/devices\/\d+\/backup$/.test(new URL(r.url()).pathname));
  await row.getByRole("button", { name: "Back up now" }).click();
  const answer = await posted;
  expect(new URL(answer.url()).pathname.startsWith(prefix + "/devices/"), answer.url()).toBe(true);
  expect(answer.status(), "backup post").toBeLessThan(400);
  const id = new URL(answer.url()).pathname.match(/devices\/(\d+)\/backup$/)![1];
  await expect(page.locator("#list-notice")).not.toContainText("Not found");
  await page.goto(`${base}/devices/${id}/backups`);
  await expect(page.locator(".bk-row details.bk-files")).toHaveCount(1, { timeout: 60_000 });
  const link = page.locator(".bk-row .bk-fbox").getByRole("link", { name: "Download .tar" });
  expect((await link.getAttribute("href"))!.startsWith(prefix + "/"), "the download link").toBe(true);
  const [download] = await Promise.all([page.waitForEvent("download"), link.click()]);
  expect(download.url().startsWith(origin + prefix + "/"), download.url()).toBe(true);
  expect(download.suggestedFilename()).toContain("-files.tar");
  const path = await download.path();
  expect(readFileSync(path!).subarray(0, 25).toString()).toBe(".tasmofleet-manifest.json");
  expect(seen.outside, "requests outside the ingress prefix").toEqual([]);
});

// Why: an upload is the one request the Supervisor has to carry whole. This proves that the upload path and the
// prefix work: a refused but full-size body goes through the proxy and the app's own answer (a reason) comes back.
// It does not measure the Supervisor's buffer. The largest upload the app accepts (a custom firmware, 8.25 MiB;
// the import takes 3 MiB, the builder 1 MiB) stays below the 16 MiB the Supervisor documents as its buffer limit,
// which is why config.yaml has no ingress_stream; that limit is taken from its documentation, not measured here.
test("a custom firmware upload and an import upload reach the app through the prefix", { tag: "@core" }, async ({ page }) => {
  test.setTimeout(90_000);
  await page.setExtraHTTPHeaders(admin);
  const seen = watch(page);
  await page.goto(base + "/firmware");
  await page.getByRole("link", { name: "choose a file" }).click();
  await expect(page.locator("dialog[open]")).toBeVisible();
  await page.getByLabel("Label").fill("ingress build");
  await page.getByLabel("Version").fill("16.1.0");
  // 8 MiB of filler: far beyond a real image's header check, so the app refuses it with a reason of its own
  await page.locator('input[name="image"]').setInputFiles(upload("big.bin", 8 << 20));
  const sent = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname.endsWith("/firmware/custom"));
  await page.getByRole("button", { name: "Upload" }).click();
  const answer = await sent;
  expect(new URL(answer.url()).pathname.startsWith(prefix + "/"), answer.url()).toBe(true);
  await expect(page.locator("#custom-result")).toContainText("not a Tasmota/ESP firmware image");

  // the import: a file chosen on the Add devices page posts to the same prefix and answers with the plan
  const csv = `1,"ingress-probe",127.0.0.1,,,bulb_1,1,1,0,0,1,80,"ingress-probe",0,ingress-probe,0\n`;
  await page.goto(base + "/devices/new");
  const planned = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).origin === origin);
  await page.setInputFiles('input[name="files"]', { name: "devices.csv", mimeType: "text/csv", buffer: Buffer.from(csv) });
  const plan = await planned;
  expect(new URL(plan.url()).pathname.startsWith(prefix + "/"), plan.url()).toBe(true);
  expect(plan.status()).toBeLessThan(400);
  await expect(page.getByRole("heading", { name: "Import plan" })).toBeVisible();
  expect(seen.outside, "requests outside the ingress prefix").toEqual([]);
});

// Why (security round of #1598): a Home Assistant user's stream ends at every recheck (SSERecheck, 20 s) and the
// browser opens it again through the Supervisor. The reconnect must be invisible: the ticked devices stay ticked,
// the bulk bar keeps its count, and the "Reconnecting" banner never shows (live.js keeps a repaired drop silent for
// 15 s). This waits for one real stream end, about 25 s, because the interval has no setting on purpose.
test("a tab keeps its selection and shows no banner while the stream ends and reconnects", async ({ page }) => {
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.setExtraHTTPHeaders(admin);
  await page.addInitScript(() => {
    const w = window as unknown as { __opens: number; __states: string[]; __log: string[] };
    w.__opens = 0;
    w.__states = [];
    w.__log = [];
    document.addEventListener("htmx:sseOpen", () => {
      w.__opens++;
      w.__log.push(`${Math.round(performance.now())} open`);
    });
    window.addEventListener("htmx:afterSwap", (e) => {
      if ((e.target as Element).id === "devtable") {
        w.__log.push(`${Math.round(performance.now())} reload`);
      }
    }, true);
    new MutationObserver(() => w.__states.push(document.documentElement.getAttribute("data-live") ?? "")).observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["data-live"],
    });
  });
  await page.goto(base + "/devices");
  await expect(page.locator("html")).toHaveAttribute("data-live", "live", { timeout: 20_000 });
  const rows = page.locator("table[data-table=devices] tbody tr");
  await rows.nth(0).locator("input[name=id]").check();
  await rows.nth(1).locator("input[name=id]").check();
  const bar = page.getByRole("region", { name: "Selected devices" });
  await expect(bar).toContainText("2 devices selected");
  // the first open is the page's own; the second is the reconnect after the recheck ended the stream
  await expect.poll(async () => (await page.evaluate(() => (window as unknown as { __opens: number }).__opens)), { timeout: 60_000, intervals: [1000] }).toBeGreaterThanOrEqual(2);
  await expect(bar).toContainText("2 devices selected");
  await expect(rows.nth(0).locator("input[name=id]")).toBeChecked();
  await expect(rows.nth(1).locator("input[name=id]")).toBeChecked();
  const seen = await page.evaluate(() => {
    const w = window as unknown as { __states: string[]; __log: string[] };
    return { states: w.__states, log: w.__log };
  });
  expect(seen.states.filter((s) => s !== "live"), "the indicator never left live").toEqual([]);
  // the list reloads on every inventory event while the fleet settles (also on a direct tab); what the reconnect
  // adds is the one reload of the resync right after the second open, never a train of them
  const reopened = Number(seen.log.filter((l) => l.endsWith(" open"))[1].split(" ")[0]);
  const after = seen.log.filter((l) => l.endsWith(" reload") && Number(l.split(" ")[0]) >= reopened && Number(l.split(" ")[0]) < reopened + 3000);
  expect(after.length, `reloads within 3 s of the reconnect: ${seen.log.join(" | ")}`).toBeLessThanOrEqual(1);
});
